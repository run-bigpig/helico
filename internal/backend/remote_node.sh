# Executed by /bin/sh on the selected Linux host or WSL distro.
set -eu
umask 077
profile=$1
cache=$2
archive=$3
checksum=$4
mode=$5
shift 5

usable() {
    [ -x "$1/bin/node" ] && [ -x "$1/bin/npm" ] && [ -x "$1/bin/npx" ] &&
        "$1/bin/node" -e 'process.exit(Number(process.versions.node.split(".")[0]) >= 24 ? 0 : 1)' &&
        "$1/bin/node" "$1/lib/node_modules/npm/bin/npm-cli.js" --version >/dev/null &&
        "$1/bin/node" "$1/lib/node_modules/npm/bin/npx-cli.js" --version >/dev/null
}

# This also accepts a private runtime supplied by an older backend archive.
if usable "$profile" 2>/dev/null; then exit 0; fi
mkdir -p "$cache" "$(dirname "$profile")"
work=$(mktemp -d "$cache/.setup.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
activate() {
    ln -s "$1" "$work/active" && mv -Tf "$work/active" "$profile"
}
publish() {
    destination=$1
    if ! mv -T "$work/runtime" "$destination" 2>/dev/null && ! usable "$destination" 2>/dev/null; then
        # Another desktop may have published this version concurrently.
        # If the existing copy is damaged, leave it in place for running processes.
        destination=$(mktemp -d "$destination.XXXXXXXX") || return 1
        mv -T "$work/runtime" "$destination" || return 1
    fi
    activate "$destination"
}

# Read interactive login files for bash and zsh, where nvm is often configured.
# Frame the result so a greeting printed by the shell does not become a path.
tools='printf "\nhelico-node-tools\n"; command -v node && command -v npm && command -v npx && printf "helico-node-end\n"'
login_shell=${SHELL:-/bin/sh}
case "${login_shell##*/}" in
    bash|zsh) login_flags=-ilc ;;
    *) login_flags=-lc ;;
esac
system_profile() {
    paths=$(printf '%s\n' "$1" | sed -n '/^helico-node-tools$/,/^helico-node-end$/p')
    [ "$(printf '%s\n' "$paths" | sed -n '5p')" = helico-node-end ] || return 1
    node=$(printf '%s\n' "$paths" | sed -n '2p')
    npm=$(printf '%s\n' "$paths" | sed -n '3p')
    npx=$(printf '%s\n' "$paths" | sed -n '4p')
    for exe in "$node" "$npm" "$npx"; do
        case "$exe" in /*) [ -x "$exe" ] || return 1 ;; *) return 1 ;; esac
    done
    npm=$(readlink -f "$npm") && npx=$(readlink -f "$npx") || return 1
    root="$work/runtime"
    scripts="$root/lib/node_modules/npm/bin"
    mkdir -p "$root/bin" "$scripts" &&
        ln -sf "$node" "$root/bin/node" &&
        ln -sf "$npm" "$scripts/npm-cli.js" &&
        ln -sf "$npx" "$scripts/npx-cli.js" &&
        ln -sf ../lib/node_modules/npm/bin/npm-cli.js "$root/bin/npm" &&
        ln -sf ../lib/node_modules/npm/bin/npx-cli.js "$root/bin/npx" || return 1
    usable "$root" 2>/dev/null || return 1
    id=$(printf '%s\n' "$node" "$npm" "$npx" | sha256sum)
    publish "$cache/system-${id%% *}"
}
if found=$("$login_shell" "$login_flags" "$tools" </dev/null 2>/dev/null) && system_profile "$found"; then exit 0; fi
if found=$(/bin/sh -c "$tools") && system_profile "$found"; then exit 0; fi

managed="$cache/${archive%.tar.gz}"
for installed in "$managed" "$managed".* "$(dirname "$profile")/../../"*/mcp-runtime/"${profile##*/}"; do
    if [ -f "$installed/.distribution-sha256" ] && [ "$(cat "$installed/.distribution-sha256")" = "$checksum" ] &&
        usable "$installed" 2>/dev/null; then
        activate "$(realpath "$installed")"
        exit 0
    fi
done
verify() { printf '%s  %s\n' "$checksum" "$work/archive" | sha256sum -c - >/dev/null; }
if [ "$mode" = stdin ]; then
    cat > "$work/archive"
    verify
else
    got=
    for url in "$@"; do
        if command -v curl >/dev/null 2>&1; then
            curl -fsSL --connect-timeout 10 --max-time 240 --max-filesize 134217728 -o "$work/archive" "$url" || continue
        elif command -v wget >/dev/null 2>&1; then
            wget -q -T 30 -t 1 -O "$work/archive" "$url" || continue
        else
            break
        fi
        if verify; then got=yes; break; fi
    done
    # Tell the desktop to supply the verified archive over the existing connection.
    [ -n "$got" ] || exit 75
fi
# Replace any unsuccessful system probe with files from the checked distribution.
rm -rf -- "$work/runtime"
mkdir "$work/runtime"
prefix=${archive%.tar.gz}
tar -xzf "$work/archive" -C "$work/runtime" --strip-components=1 \
    "$prefix/bin/node" "$prefix/bin/npm" "$prefix/bin/npx" "$prefix/lib/node_modules/npm" "$prefix/LICENSE"
usable "$work/runtime"
printf '%s\n' "$checksum" > "$work/runtime/.distribution-sha256"
publish "$managed"
