package core

import (
	"net/http"
	"net/url"
	"strings"
	"unsafe"

	"golang.org/x/net/http/httpproxy"
	"golang.org/x/sys/windows"
)

var (
	getCurrentUserProxy        = windows.NewLazySystemDLL("winhttp.dll").NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	freeProxyString            = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
	defaultCodexUsageTransport = newWindowsCodexUsageTransport()
)

func newWindowsCodexUsageTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(request *http.Request) (*url.URL, error) {
		config := httpproxy.FromEnvironment()
		if request.URL.Scheme == "https" && config.HTTPSProxy == "" {
			servers, bypass := currentUserManualProxy()
			applyWindowsHTTPSProxy(config, servers, bypass)
		}
		return config.ProxyFunc()(request.URL)
	}
	return transport
}

func currentUserManualProxy() (servers, bypass string) {
	// WINHTTP_CURRENT_USER_IE_PROXY_CONFIG owns three GlobalAlloc strings.
	var settings struct {
		AutoDetect uint32
		AutoConfig *uint16
		Proxy      *uint16
		Bypass     *uint16
	}
	ok, _, _ := getCurrentUserProxy.Call(uintptr(unsafe.Pointer(&settings)))
	if ok == 0 {
		return "", ""
	}
	servers = windows.UTF16PtrToString(settings.Proxy)
	bypass = windows.UTF16PtrToString(settings.Bypass)
	for _, value := range []*uint16{settings.AutoConfig, settings.Proxy, settings.Bypass} {
		if value != nil {
			freeProxyString.Call(uintptr(unsafe.Pointer(value)))
		}
	}
	return servers, bypass
}

func applyWindowsHTTPSProxy(config *httpproxy.Config, servers, bypass string) {
	// Windows lists either a single proxy or a semicolon-separated map by protocol.
	if strings.Contains(servers, "=") {
		for entry := range strings.SplitSeq(servers, ";") {
			scheme, value, found := strings.Cut(entry, "=")
			if found && strings.EqualFold(strings.TrimSpace(scheme), "https") {
				config.HTTPSProxy = strings.TrimSpace(value)
				break
			}
		}
	} else {
		config.HTTPSProxy = strings.TrimSpace(servers)
	}
	config.NoProxy += "," + strings.Join(strings.FieldsFunc(bypass, func(r rune) bool {
		return r == ';' || r == ' ' || r == '\t'
	}), ",")
}
