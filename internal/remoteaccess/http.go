package remoteaccess

import (
	"net"
	"net/http"
	"strings"

	"helico/internal/gateway"
)

func (service *Service) routes() {
	service.mux.Handle("GET "+gateway.BridgeHealthPath, service.bridge)
	service.mux.Handle("GET /v1/computer/", service.bridge)
	service.mux.Handle("GET /v1/phone/", service.bridge)
	service.mux.Handle("GET /v1/accept/", service.bridge)
}

func (service *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if "https://"+r.Host != service.config.Origin {
		http.Error(w, "Public origin host required", http.StatusForbidden)
		return
	}
	if r.TLS == nil && !service.config.AllowHTTP && (!service.config.TrustedTLSProxy || r.Header.Get("X-Forwarded-Proto") != "https") {
		http.Error(w, "HTTPS origin required", http.StatusForbidden)
		return
	}
	// In proxy mode the listener is restricted to loopback. The TLS proxy
	// overwrites X-Real-IP, giving both entry points the same client IP for quotas.
	if r.TLS == nil && service.config.TrustedTLSProxy {
		if address := net.ParseIP(r.Header.Get("X-Real-IP")); address != nil {
			r = r.WithContext(r.Context())
			r.RemoteAddr = net.JoinHostPort(address.String(), "0")
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	websocketSource := strings.Replace(service.config.Origin, "https://", "wss://", 1)
	// The no-script srcdoc preview inherits the page's policy and needs inline CSS.
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'none'; frame-src 'none'; frame-ancestors 'none'; form-action 'self'; img-src 'self' blob: data:; connect-src 'self' "+websocketSource)
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		w.Header().Set("Cache-Control", "no-store")
		service.mux.ServeHTTP(w, r)
		return
	}
	if r.URL.Path != "/" && r.URL.Path != "/index.html" && (!strings.HasPrefix(r.URL.Path, "/assets/") ||
		strings.Contains(r.URL.Path, "..") || strings.HasSuffix(r.URL.Path, "/")) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	service.handler.ServeHTTP(w, r)
}
