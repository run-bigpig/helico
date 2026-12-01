package daemon

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func Endpoint(home string) string {
	return `\\.\pipe\helico-` + endpointName() + "-" + shortHomeHash(absHome(home))
}

func Listen(home string) (net.Listener, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	config := &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + user.User.Sid.String() + ")"}
	return winio.ListenPipe(Endpoint(home), config)
}

func DialContext(ctx context.Context, home string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, Endpoint(home))
}
