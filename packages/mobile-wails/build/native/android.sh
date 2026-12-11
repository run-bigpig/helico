#!/usr/bin/env bash
set -euo pipefail

sdk=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}
if [[ -z $sdk ]]; then
    if [[ $(uname -s) == Darwin ]]; then sdk=$HOME/Library/Android/sdk; else sdk=$HOME/Android/Sdk; fi
fi
export ANDROID_HOME=$sdk
ndk=${ANDROID_NDK_HOME:-$sdk/ndk/29.0.14206865}
case $(uname -s) in
    Darwin) host=darwin-x86_64 ;;
    Linux) host=linux-x86_64 ;;
    *) echo 'Build Android from a macOS or Linux shell.' >&2; exit 1 ;;
esac
tools=$ndk/toolchains/llvm/prebuilt/$host/bin
action=${1:?expected compile, release, bundle, or device}
architectures=("${ARCH:-arm64}")
if [[ ${architectures[0]} == fat ]]; then architectures=(arm64 arm amd64); fi
build=build/android
if [[ -z ${ANDROID_KEYSTORE_FILE:-} && ${HELICO_REQUIRE_RELEASE_KEY:-} == 1 && ( $action == release || $action == bundle ) ]]; then
    echo 'A release keystore is required for this build.' >&2
    exit 1
fi
if [[ -n ${ANDROID_KEYSTORE_FILE:-} ]]; then
    export ANDROID_KEYSTORE_FILE="$(cd "$(dirname "$ANDROID_KEYSTORE_FILE")" && pwd)/$(basename "$ANDROID_KEYSTORE_FILE")"
fi

abis=()
for architecture in "${architectures[@]}"; do
    case $architecture in
        arm) abi=armeabi-v7a; target=armv7a-linux-androideabi ;;
        arm64) abi=arm64-v8a; target=aarch64-linux-android ;;
        amd64) abi=x86_64; target=x86_64-linux-android ;;
        *) echo "Unsupported Android architecture: $architecture" >&2; exit 1 ;;
    esac
    abis+=("$abi")
    cc=$tools/${target}24-clang
    if [[ ! -x $cc ]]; then
        echo "Android NDK r29 compiler not found: $cc" >&2
        exit 1
    fi
    output=$build/app/src/main/jniLibs/$abi/libwails.so
    mkdir -p "$(dirname "$output")"
    flags=()
    if [[ $action == release || $action == bundle ]]; then flags=(-tags production -trimpath -ldflags='-s -w'); fi
    GOOS=android GOARCH=$architecture GOARM=7 CGO_ENABLED=1 CC="$cc" CXX="$cc++" \
        go build -buildvcs=false -buildmode=c-shared -overlay "$build/overlay.json" "${flags[@]}" -o "$output" .
done

[[ $action == compile ]] && exit 0
HELICO_ANDROID_ABIS=$(IFS=,; echo "${abis[*]}")
export HELICO_ANDROID_ABIS
mkdir -p bin
case $action in
    release)
        (cd "$build" && ./gradlew --no-daemon assembleRelease)
        suffix=${abis[0]}
        if [[ ${#abis[@]} -gt 1 ]]; then suffix=universal; fi
        version=${HELICO_MOBILE_VERSION:-1.0.0}
        if [[ ! $version =~ ^[0-9]+[.][0-9]+[.][0-9]+([.-][A-Za-z0-9.-]+)?$ ]]; then
            echo 'Invalid Helico mobile release version' >&2
            exit 1
        fi
        cp "$build/app/build/outputs/apk/release/app-release.apk" "bin/helico-${version}-android-${suffix}.apk"
        ;;
    bundle)
        (cd "$build" && ./gradlew --no-daemon bundleRelease)
        cp "$build/app/build/outputs/bundle/release/app-release.aab" bin/helico.aab
        ;;
    device)
        adb=$sdk/platform-tools/adb
        device=${DEVICE_ID:-}
        if [[ -z $device ]]; then
            device=$("$adb" devices | awk '$2 == "device" && $1 !~ /^emulator-/ { count++; serial=$1 } END { if (count == 1) print serial }')
        fi
        if [[ -z $device ]]; then
            echo 'Connect one Android device or set DEVICE_ID to its adb serial.' >&2
            exit 1
        fi
        (cd "$build" && ./gradlew --no-daemon assembleDebug)
        "$adb" -s "$device" install -r "$build/app/build/outputs/apk/debug/app-debug.apk"
        "$adb" -s "$device" shell am start -n dev.helico.mobile/com.wails.app.MainActivity
        ;;
    *) echo "Unsupported build action: $action" >&2; exit 1 ;;
esac
