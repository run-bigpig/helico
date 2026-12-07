package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/go-hclog"
	hashicorp "github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"google.golang.org/grpc"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
)

type Program struct {
	Executable string
	Identity   plugin.Identity
	Env        []string
	SHA256     string
}

var environmentName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

func environment(names []string) ([]string, error) {
	values := []string{"PATH=" + os.Getenv("PATH")}
	for _, name := range names {
		if !environmentName.MatchString(name) || strings.HasPrefix(name, "NODE_") || strings.HasPrefix(name, "ELECTRON_") ||
			strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") || strings.HasPrefix(name, "PLUGIN_") ||
			strings.HasPrefix(name, "HELICO_") || name == "GODEBUG" || name == "GOMEMLIMIT" || name == "GOGC" {
			return nil, fmt.Errorf("plugin cannot declare environment variable %q", name)
		}
		if value, found := os.LookupEnv(name); found && name != "PATH" {
			values = append(values, name+"="+value)
		}
	}
	return values, nil
}

// Run starts one process, verifies the package identity, and releases the process after the operation.
func (p Program) Run(ctx context.Context, operation pluginv1.Operation, params json.RawMessage, callbacks plugin.Host) (json.RawMessage, error) {
	if _, valid := pluginv1.Operation_name[int32(operation)]; !valid || operation == pluginv1.Operation_OPERATION_UNSPECIFIED ||
		len(params) > plugin.MaxInput || !json.Valid(params) {
		return nil, errors.New("invalid native plugin operation or parameters")
	}
	timeout := 2 * time.Minute
	switch operation {
	case pluginv1.Operation_OPERATION_LOGIN:
		timeout = 15 * time.Minute
	case pluginv1.Operation_OPERATION_PAGE:
		timeout = time.Minute
	}
	return p.withClient(ctx, timeout, func(ctx context.Context, handle *plugin.Client) (json.RawMessage, error) {
		return handle.Invoke(ctx, operation, params, callbacks)
	})
}

func (p Program) Verify(ctx context.Context) error {
	_, err := p.withClient(ctx, 10*time.Second, func(context.Context, *plugin.Client) (json.RawMessage, error) { return nil, nil })
	return err
}

func (p Program) withClient(ctx context.Context, timeout time.Duration, invoke func(context.Context, *plugin.Client) (json.RawMessage, error)) (json.RawMessage, error) {
	if !filepath.IsAbs(p.Executable) || p.Identity.ID == "" || p.Identity.Version == "" {
		return nil, errors.New("invalid native plugin entry")
	}
	if info, err := os.Lstat(p.Executable); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("native plugin executable is unavailable")
	}
	if p.SHA256 != "" {
		if checksum, err := binaryDigest(p.Executable); err != nil || checksum != p.SHA256 {
			return nil, errors.New("native plugin executable checksum mismatch")
		}
	}
	env, err := environment(p.Env)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	client := hashicorp.NewClient(&hashicorp.ClientConfig{
		HandshakeConfig:  plugin.Handshake,
		VersionedPlugins: plugin.ClientPlugins(),
		AllowedProtocols: []hashicorp.Protocol{hashicorp.ProtocolGRPC},
		AutoMTLS:         true,
		SkipHostEnv:      true,
		StartTimeout:     min(8*time.Second, time.Until(deadline)),
		Logger:           hclog.NewNullLogger(),
		GRPCDialOptions:  []grpc.DialOption{grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(plugin.MaxInput + 1024))},
		RunnerFunc: func(_ hclog.Logger, spec *exec.Cmd, _ string) (runner.Runner, error) {
			command := exec.Command(p.Executable)
			command.Dir = filepath.Dir(p.Executable)
			command.Env = append(slices.Clone(env), spec.Env...)
			return newRunner(command)
		},
	})
	defer client.Kill()
	connection, err := client.Client()
	if err != nil {
		return nil, err
	}
	dispensed, err := connection.Dispense(plugin.Name)
	if err != nil {
		return nil, err
	}
	handle, ok := dispensed.(*plugin.Client)
	if !ok {
		return nil, errors.New("native plugin negotiated an invalid service")
	}
	identity, err := handle.Handshake(ctx, nil)
	if err != nil {
		return nil, err
	}
	if identity.ID != p.Identity.ID || identity.Version != p.Identity.Version ||
		!sameDeclarations(identity.Sources, p.Identity.Sources) || !sameDeclarations(identity.Pages, p.Identity.Pages) ||
		!sameDeclarations(identity.Tools, p.Identity.Tools) {
		return nil, errors.New("native plugin handshake does not match its manifest")
	}
	return invoke(ctx, handle)
}

func sameDeclarations(left, right []string) bool {
	left, right = slices.Clone(left), slices.Clone(right)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}
