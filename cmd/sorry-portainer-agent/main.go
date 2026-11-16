package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/serialexp/sorry-portainer/internal/agentcred"
	"github.com/serialexp/sorry-portainer/internal/config"
	"github.com/serialexp/sorry-portainer/internal/imagecheck"
	"github.com/serialexp/sorry-portainer/internal/podman"
	"github.com/serialexp/sorry-portainer/internal/protocol"
	"github.com/serialexp/sorry-portainer/internal/registryvault"
	"github.com/serialexp/sorry-portainer/internal/relay"
	"github.com/serialexp/sorry-portainer/internal/secrets"
	"github.com/serialexp/sorry-portainer/internal/stacks"
	"github.com/serialexp/sorry-portainer/internal/unixsock"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "setup" {
		if err := runSetup(context.Background(), os.Args[2:], os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "setup-containers-conf" {
		if err := runSetupContainersConf(os.Args[2:], os.Stdout, podmanRunning); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "oci-hook" {
		os.Exit(runOCIHook(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "enroll" {
		var prompt io.Writer
		if isTerminal(os.Stdin) {
			prompt = os.Stderr
		}
		if err := runEnroll(os.Args[2:], os.Stdin, prompt, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := detachFromServiceUnit(); err != nil {
		log.Fatal(err)
	}
	configPath := flag.String("config", "", "JSON agent configuration file")
	flag.Parse()
	var cfg config.Agent
	var err error
	if *configPath != "" {
		cfg, err = config.LoadAgentFile(*configPath)
	} else {
		cfg, err = config.AgentFromEnv()
	}
	if err != nil {
		log.Fatal(err)
	}
	client, err := podman.NewWithPrefix(cfg.Prefix)
	if err != nil {
		log.Fatal(err)
	}
	holder, err := agentcred.LoadHolder(cfg.CredentialFile)
	if err != nil {
		log.Fatal(err)
	}
	ca, err := agentcred.ReadCA(cfg.CAFile)
	if err != nil {
		log.Fatal(err)
	}
	// The holder is read at every handshake, so a renewed certificate is
	// used from the next connection on.
	tlsConfig := agentcred.ClientTLS(ca, cfg.ServerName, holder, time.Now)
	// SIGTERM from systemd cancels in-flight operations and waits for them.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logins, err := startRegistryLogins(cfg.HostID)
	if err != nil {
		log.Fatalf("registry logins: %v", err)
	}
	if err := checkCompose(ctx, client, cfg.ComposeProvider); err != nil {
		log.Fatal(err)
	}
	// Podman cannot report volume sizes, so a background scan measures them.
	client.StartVolumeSizeScan(ctx, podman.DefaultVolumeSizeInterval, log.Printf)

	vault, err := startSecretSupport(ctx, cfg)
	if err != nil {
		log.Fatalf("stack secrets: %v", err)
	}
	bootID, err := readBootID()
	if err != nil {
		log.Fatalf("read host boot ID: %v", err)
	}
	manager := stacks.New(cfg.StateDir+"/stacks", cfg.Prefix, stacks.NewComposeExecutor(cfg.ComposeProvider))
	manager.EnableSecrets(stacks.SecretSupport{HostID: cfg.HostID, Vault: vault, Containers: client})
	manager.EnableRuntimeStatus(client)
	checker := imagecheck.New(imagecheck.NewRemoteRegistry(logins), imagecheck.Options{
		// A failure is cached for the checker's TTL, so this logs each
		// image at most once per TTL. The whole error says what the
		// registry answered; held passwords are scrubbed from it.
		OnFailure: func(ref string, err error) {
			log.Printf("image check %s with %s: %s", ref, logins.Describe(logins.LoginFor(ref)), logins.Scrubber().Scrub(err.Error()))
		},
	})
	manager.EnableImageChecks(client, checker)
	manager.EnableRegistryLogins(logins)
	// A new login set makes earlier registry answers stale, and may be what
	// a waiting stack needs.
	logins.OnCommit(func() {
		checker.Flush()
		manager.LoginsChanged(ctx)
	})
	manager.Logf = log.Printf
	manager.SetBootID(bootID)
	// After a reboot, bring back the stacks that were up. Stacks with secrets
	// wait for the master's push, which arrives once the relay connects.
	go manager.Resume(ctx)
	agent := &relay.Agent{HostID: cfg.HostID, Prefix: cfg.Prefix, Handler: client, Stacks: manager,
		Registries: registryvault.Relay{Vault: logins},
		Describe: func(info *protocol.HostInfo) {
			describeHost(info)
			info.RegistrySetID = logins.SetID()
		}}
	renewer := &agentcred.Renewer{HostID: cfg.HostID, ServerURL: cfg.ServerURL, ServerName: cfg.ServerName, CA: ca,
		Dir: filepath.Dir(cfg.CredentialFile), CredentialFile: cfg.CredentialFile, Holder: holder,
		// The master promotes the new certificate when the agent connects
		// with it, so reconnect once current work has drained.
		OnRenewed: agent.RequestReconnect, Logf: log.Printf}
	go func() {
		if err := renewer.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("certificate renewal stopped: %v", err)
		}
	}()
	err = relay.RunAgent(ctx, agent, relay.ReconnectOptions{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			return relay.DialAgent(ctx, cfg.ServerURL, tlsConfig)
		},
		OnDisconnect: func(err error, wait time.Duration) {
			log.Printf("relay connection ended: %v; reconnecting in %s", err, wait.Round(time.Millisecond))
		},
	})
	if !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

// detachFromServiceUnit removes INVOCATION_ID, which systemd sets for the
// agent's service. While it is set, Podman leaves each container's conmon in
// the calling unit's cgroup (libpod/oci_conmon_linux.go) instead of its own
// scope, so stopping or restarting the agent kills every conmon it started
// and leaves the containers stuck in "stopping". Podman's own API service
// unsets it for the same reason. Every Podman command the agent runs inherits
// its environment, so clearing it here covers all of them.
func detachFromServiceUnit() error {
	return os.Unsetenv("INVOCATION_ID")
}

// checkCompose refuses to start with a podman-compose that cannot drive this
// host's Podman, so the mismatch shows at deploy time instead of when a stack
// is next brought up.
func checkCompose(ctx context.Context, client *podman.Client, provider string) error {
	info, err := client.Info(ctx)
	if err != nil {
		return fmt.Errorf("read the Podman version: %w", err)
	}
	version, err := stacks.CheckComposeProvider(ctx, provider, info.EngineVersion)
	if err != nil {
		return err
	}
	log.Printf("compose: %s %s, Podman %s", provider, version, info.EngineVersion)
	return nil
}

// readBootID returns the kernel's random ID for this boot. The stack manager
// compares it with the boot a stack last came up in to tell a host reboot
// (bring stacks back) from an agent restart (they are still running).
func readBootID() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", errors.New("empty boot ID")
	}
	return id, nil
}

// startRegistryLogins opens the registry login vault, reading back the set
// an earlier run left, and points every Podman command the agent runs, and
// podman-compose's, at its auth file. It must run before any Podman command.
func startRegistryLogins(hostID string) (*registryvault.Vault, error) {
	dir, err := registryvault.DefaultDir()
	if err != nil {
		return nil, err
	}
	logins, err := registryvault.Open(dir, hostID, registryvault.Options{Logf: log.Printf})
	if err != nil {
		return nil, err
	}
	if err := os.Setenv("REGISTRY_AUTH_FILE", logins.Path()); err != nil {
		return nil, err
	}
	log.Printf("registry logins: %s (set %q)", logins.Path(), logins.SetID())
	return logins, nil
}

// startSecretSupport opens the hook socket and writes the hook JSON. The
// vault lives for the whole process, across relay reconnects.
func startSecretSupport(ctx context.Context, cfg config.Agent) (*secrets.Vault, error) {
	socket := cfg.SecretSocket
	if socket == "" {
		var err error
		if socket, err = secrets.DefaultSocketPath(cfg.HostID); err != nil {
			return nil, err
		}
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if executable, err = filepath.EvalSymlinks(executable); err != nil {
		return nil, err
	}
	listener, err := unixsock.Listen(socket)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", socket, err)
	}
	hookFile, err := secrets.WriteHookConfig(cfg.OCIHooksDir, executable, cfg.HostID, socket)
	if err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("write OCI hook: %w", err)
	}
	vault := secrets.NewVault()
	server := &secrets.SocketServer{HostID: cfg.HostID, Vault: vault}
	go func() {
		if err := server.Serve(ctx, listener); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatalf("secret socket failed: %v", err)
		}
	}()
	log.Printf("stack secrets: socket %s, hook %s (its directory must be in containers.conf hooks_dir)", socket, hookFile)
	return vault, nil
}

func describeHost(info *protocol.HostInfo) {
	// startSecretSupport is fatal on failure, so a connected agent is ready.
	info.SecretsReady = true
	swap, err := secrets.SwapActive()
	if err != nil {
		info.SecretsProblem = "cannot tell whether swap is active: " + err.Error()
		swap = true
	}
	info.SwapActive = swap
}

// runOCIHook is the OCI createRuntime hook. A non-zero exit makes the runtime
// refuse to start the container.
func runOCIHook(args []string) int {
	flags := flag.NewFlagSet("oci-hook", flag.ContinueOnError)
	hostID := flags.String("host-id", "", "agent host ID")
	socket := flags.String("socket", "", "agent secret socket")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *hostID == "" || *socket == "" {
		fmt.Fprintln(os.Stderr, "sorry-portainer oci-hook: --host-id and --socket are required")
		return 2
	}
	// Stay inside the hook's timeout so our error is what gets reported.
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(secrets.HookTimeoutSeconds-3)*time.Second)
	defer cancel()
	if err := secrets.RunHook(ctx, os.Stdin, secrets.HookOptions{HostID: *hostID, Socket: *socket}); err != nil {
		fmt.Fprintf(os.Stderr, "sorry-portainer oci-hook: %v\n", err)
		return 1
	}
	return 0
}
