package core

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"helico/internal/gateway"
	"helico/internal/protocol"
)

func mobileBridgeInstall(bundle string) (map[string]string, error) {
	binaries := make(map[string]string, 2)
	for _, arch := range []string{"amd64", "arm64"} {
		data, err := os.ReadFile(filepath.Join(bundle, "linux-"+arch, "helico-bridge"))
		if os.IsNotExist(err) {
			return nil, protocol.Reject("mobile-bridge-unbuilt", "the Go bridge binaries are missing from the installation")
		}
		if err != nil {
			return nil, err
		}
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		if _, err := writer.Write(data); err != nil {
			return nil, err
		}
		if err := writer.Close(); err != nil {
			return nil, err
		}
		binaries[arch] = base64.StdEncoding.EncodeToString(compressed.Bytes())
	}
	var script strings.Builder
	script.WriteString(`bash <<'HELICO_BRIDGE'
set -euo pipefail
mkdir -p /opt/helico-bridge
temp=$(mktemp /opt/helico-bridge/.bridge.XXXXXX)
trap 'rm -f "$temp"' EXIT
case "$(uname -m)" in
`)
	for _, target := range []struct{ machine, arch, marker string }{
		{"x86_64", "amd64", "BRIDGE_AMD64"}, {"aarch64|arm64", "arm64", "BRIDGE_ARM64"},
	} {
		fmt.Fprintf(&script, "  %s)\n    base64 -d <<'%s' | gzip -d > \"$temp\"\n", target.machine, target.marker)
		for data := binaries[target.arch]; len(data) > 0; {
			count := min(76, len(data))
			script.WriteString(data[:count])
			script.WriteByte('\n')
			data = data[count:]
		}
		fmt.Fprintf(&script, "%s\n    ;;\n", target.marker)
	}
	fmt.Fprintf(&script, `  *) echo 'Supported bridge server architectures are x86_64 and arm64.' >&2; exit 1 ;;
esac
chmod 0755 "$temp"
mv -f "$temp" /opt/helico-bridge/helico-bridge
cat > /etc/systemd/system/helico-bridge.service <<'SERVICE'
[Unit]
Description=helico phone bridge
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/opt/helico-bridge/helico-bridge --port %[1]s --data /var/lib/helico-bridge
Restart=always
RestartSec=3
DynamicUser=yes
StateDirectory=helico-bridge
NoNewPrivileges=yes

[Install]
WantedBy=multi-user.target
SERVICE
systemctl daemon-reload
systemctl enable helico-bridge
systemctl restart helico-bridge
if systemctl is-active -q firewalld 2>/dev/null; then
  firewall-cmd --permanent --add-port=%[1]s/tcp
  firewall-cmd --reload
fi
if command -v ufw >/dev/null 2>&1 && ufw status | grep -q 'Status: active'; then
  ufw allow %[1]s/tcp
fi
systemctl is-active helico-bridge
echo "Done. Allow TCP %[1]s in your cloud provider's firewall or security group too."
HELICO_BRIDGE
`, gateway.BridgeDefaultPort)
	return map[string]string{"script": script.String()}, nil
}
