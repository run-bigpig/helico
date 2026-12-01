package gateway

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"strconv"
)

const RelayAddress = "10.77.0.2"

type WireGuardKey struct {
	PrivateKey string `json:"privateKey"`
	PublicKey  string `json:"publicKey"`
}

type RelayKeys struct {
	Server   WireGuardKey `json:"server"`
	Computer WireGuardKey `json:"computer"`
	Phone    WireGuardKey `json:"phone"`
}

type RelayConfig struct {
	Server    string    `json:"server"`
	Port      int       `json:"port"`
	Bandwidth *float64  `json:"bandwidth"`
	Keys      RelayKeys `json:"keys"`
}

func NewRelayKeys() (RelayKeys, error) {
	var keys RelayKeys
	for _, key := range []*WireGuardKey{&keys.Server, &keys.Computer, &keys.Phone} {
		private, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return RelayKeys{}, err
		}
		key.PrivateKey = base64.StdEncoding.EncodeToString(private.Bytes())
		key.PublicKey = base64.StdEncoding.EncodeToString(private.PublicKey().Bytes())
	}
	return keys, nil
}

func (keys RelayKeys) Valid() bool {
	for _, key := range []WireGuardKey{keys.Server, keys.Computer, keys.Phone} {
		secret, err := base64.StdEncoding.DecodeString(key.PrivateKey)
		if err != nil {
			return false
		}
		private, err := ecdh.X25519().NewPrivateKey(secret)
		if err != nil || base64.StdEncoding.EncodeToString(private.PublicKey().Bytes()) != key.PublicKey {
			return false
		}
	}
	return true
}

func (config RelayConfig) computerTunnel(port int) string {
	return fmt.Sprintf(`[Interface]
Address = 10.77.0.2/32
PrivateKey = %s
MTU = 1280

[Peer]
PublicKey = %s
Endpoint = %s
AllowedIPs = 10.77.0.0/24
PersistentKeepalive = 25

[TCPServerTunnel]
ListenPort = %d
Target = 127.0.0.1:%d
`, config.Keys.Computer.PrivateKey, config.Keys.Server.PublicKey, net.JoinHostPort(config.Server, strconv.Itoa(config.Port)), port, port)
}

func (config RelayConfig) PhoneTunnel() string {
	return fmt.Sprintf(`[Interface]
PrivateKey = %s
Address = 10.77.0.3/32
MTU = 1280

[Peer]
PublicKey = %s
Endpoint = %s
AllowedIPs = 10.77.0.0/24
`, config.Keys.Phone.PrivateKey, config.Keys.Server.PublicKey, net.JoinHostPort(config.Server, strconv.Itoa(config.Port)))
}

func (config RelayConfig) ServerSetup() string {
	shaping := ""
	install := ""
	if config.Bandwidth != nil {
		rate := max(64, int(*config.Bandwidth*930))
		shaping = fmt.Sprintf("PostUp = command -v tc >/dev/null && tc qdisc replace dev %%i root handle 1: htb default 10 && tc class replace dev %%i parent 1: classid 1:10 htb rate %dkbit ceil %dkbit && tc qdisc replace dev %%i parent 1:10 handle 10: fq_codel || true\n", rate, rate)
		install = "command -v tc >/dev/null 2>&1 || dnf install -y iproute-tc 2>/dev/null || yum install -y iproute-tc 2>/dev/null || apt-get install -y iproute2 || true\n"
	}
	return fmt.Sprintf(`bash <<'HELICO_RELAY'
set -e
if ! command -v wg >/dev/null 2>&1; then
  if command -v apt-get >/dev/null 2>&1; then apt-get update && apt-get install -y wireguard-tools iptables
  elif command -v dnf >/dev/null 2>&1; then dnf install -y wireguard-tools || { dnf install -y epel-release && dnf install -y wireguard-tools; }
  else yum install -y wireguard-tools || { yum install -y epel-release && yum install -y wireguard-tools; }
  fi
fi
%sumask 077
mkdir -p /etc/wireguard
cat > /etc/wireguard/wg-helico.conf <<'EOF'
[Interface]
Address = 10.77.0.1/24
ListenPort = %d
PrivateKey = %s
MTU = 1280
PostUp = iptables -I FORWARD -i %%i -o %%i -j ACCEPT || true
PostDown = iptables -D FORWARD -i %%i -o %%i -j ACCEPT || true
%s
[Peer]
PublicKey = %s
AllowedIPs = 10.77.0.2/32

[Peer]
PublicKey = %s
AllowedIPs = 10.77.0.3/32
EOF
echo 'net.ipv4.ip_forward = 1' > /etc/sysctl.d/99-helico-relay.conf
sysctl -p /etc/sysctl.d/99-helico-relay.conf
systemctl stop wg-quick@wg-helico 2>/dev/null || true
wg-quick down wg-helico 2>/dev/null || true
systemctl enable wg-quick@wg-helico
systemctl start wg-quick@wg-helico
if systemctl is-active -q firewalld 2>/dev/null; then
  firewall-cmd --permanent --add-port=%d/udp
  firewall-cmd --permanent --zone=trusted --add-interface=wg-helico
  firewall-cmd --reload
fi
if command -v ufw >/dev/null 2>&1 && ufw status | grep -q 'Status: active'; then
  ufw allow %d/udp
  ufw route allow in on wg-helico out on wg-helico
fi
wg show wg-helico
HELICO_RELAY
`, install, config.Port, config.Keys.Server.PrivateKey, shaping, config.Keys.Computer.PublicKey,
		config.Keys.Phone.PublicKey, config.Port, config.Port)
}
