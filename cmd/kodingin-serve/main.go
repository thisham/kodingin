// Composition root for the remote run server: wire infrastructure adapters
// into the SessionRunner use case and hand it to the HTTP delivery adapter.
//
// Safe by default: an explicit loopback-style bind address and a bearer token
// are required. Terminate TLS with a reverse proxy or an SSH tunnel.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/domain/conversation"
	domain "github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/session"
	"github.com/thisham/kodingin/internal/domain/tool"
	"github.com/thisham/kodingin/internal/infrastructure/config"
	"github.com/thisham/kodingin/internal/infrastructure/helipod"
	"github.com/thisham/kodingin/internal/infrastructure/historystore"
	llmadapter "github.com/thisham/kodingin/internal/infrastructure/llm"
	"github.com/thisham/kodingin/internal/infrastructure/sessionstore"
	"github.com/thisham/kodingin/internal/infrastructure/tools"
	"github.com/thisham/kodingin/internal/infrastructure/usagestore"
	"github.com/thisham/kodingin/internal/interfaces/cli"
	remotehttp "github.com/thisham/kodingin/internal/interfaces/remote"
	"github.com/thisham/kodingin/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "kodingin-serve:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	addr := flag.String("addr", "127.0.0.1:8080", "bind address (must be explicit, e.g. 127.0.0.1:8080)")
	token := flag.String("token", os.Getenv("KODINGIN_SERVE_TOKEN"), "bearer token (or KODINGIN_SERVE_TOKEN)")
	dir := flag.String("C", ".", "working directory (sandbox root for all runs)")
	model := flag.String("model", cfg.Model, "model id")
	yes := flag.Bool("yes", false, "auto-approve writes and shell commands (off = approval required over HTTP)")
	noUI := flag.Bool("no-ui", false, "serve only the /v1 API, not the web client at /")
	allowIP := flag.String("allow-ip", "", "comma-separated client IPs/CIDRs to serve (default: any); behind a proxy combine with -trust-proxy")
	trustProxy := flag.Bool("trust-proxy", false, "take the client IP from X-Forwarded-For when the peer is a loopback reverse proxy")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("kodingin-serve v" + strings.TrimSpace(version.Current))
		return nil
	}
	if err != nil {
		return err
	}
	if err := remotehttp.ValidateBindAddr(*addr); err != nil {
		return err
	}
	if strings.TrimSpace(*token) == "" {
		return errors.New("-token (or KODINGIN_SERVE_TOKEN) is required")
	}
	if len(*token) < minTokenLen {
		return fmt.Errorf("token is too short: use at least %d characters, e.g. KODINGIN_SERVE_TOKEN=$(openssl rand -hex 24)", minTokenLen)
	}
	allow, err := remotehttp.ParseAllowList(*allowIP)
	if err != nil {
		return fmt.Errorf("-allow-ip: %w", err)
	}
	root, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}

	client := llmadapter.New(cfg.BaseURL, cfg.APIKey, *model)
	var sessions *sessionstore.Dir
	if path, err := config.SessionsDir(); err == nil {
		sessions = sessionstore.New(path)
	}
	factory := &agentFactory{client: client, root: root, maxSteps: cfg.MaxSteps, sessions: sessions}
	var saver application.SessionSaver
	if sessions != nil {
		saver = sessions
	}
	workspace := tools.Workspace{Sandbox: tools.Sandbox{Root: root}}
	runner := application.NewSessionRunner(factory, saver, *model, root, *yes)
	runner.SetWorkspace(workspace)
	log.SetOutput(os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	handler := remotehttp.NewHandler(runner, *token, ctx)
	handler.Info = remotehttp.Info{
		Version: strings.TrimSpace(version.Current), Workdir: root, Model: *model, AutoApprove: *yes,
	}
	handler.Files = workspace
	handler.Guard = remotehttp.NewGuard(allow, *trustProxy)
	if sessions != nil {
		handler.Sessions = sessions
	}
	if path, err := config.HistoryFilePath(); err == nil {
		store := historystore.New(path)
		handler.History = store
		runner.SetHistoryRecorder(store)
	}
	if path, err := config.UsageFilePath(); err == nil {
		store := usagestore.New(path)
		handler.Usage = store
		runner.SetUsageRecorder(store)
	}
	if cfg.ManagementKey != "" {
		handler.Credit = helipod.New(cfg.ManagementURL, cfg.ManagementKey)
	}
	if !*noUI {
		handler.Web = remotehttp.WebUI()
	}
	if *yes {
		log.Printf("warning: -yes auto-approves every write and shell command; do not use it on a server reachable from the internet")
	}
	server := &http.Server{
		Addr: *addr, Handler: handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	if handler.Web != nil {
		log.Printf("kodingin-serve listening on http://%s (web UI at /, API at /v1; workspace %s)", *addr, root)
	} else {
		log.Printf("kodingin-serve listening on http://%s/v1/runs (workspace %s)", *addr, root)
	}
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve: %w", err)
	}
}

// minTokenLen keeps the bearer token out of brute-force reach; the server may
// be exposed through a reverse proxy.
const minTokenLen = 32

// agentFactory builds one isolated agent per remote run. Every run gets its own
// conversation and registry; the client is shared because this command does
// not expose model or key switching at runtime.
type agentFactory struct {
	client   *llmadapter.Client
	root     string
	maxSteps int
	sessions session.Repository
}

func (f *agentFactory) Build(req domain.StartRequest) (*application.Agent, error) {
	sb := tools.Sandbox{Root: f.root}
	registry := tool.NewRegistry(
		tools.ReadFile{Sandbox: sb}, tools.WriteFile{Sandbox: sb}, tools.EditFile{Sandbox: sb},
		tools.ListDir{Sandbox: sb}, tools.Grep{Sandbox: sb}, tools.Shell{Sandbox: sb},
		tools.GoCheck{Sandbox: sb}, tools.GoTest{Sandbox: sb},
		cli.DelegateTask{Delegator: application.NewDelegationService(
			f.client,
			tool.NewRegistry(tools.ReadFile{Sandbox: sb}, tools.ListDir{Sandbox: sb}, tools.Grep{Sandbox: sb}),
			f.root, application.ChildSystemPrompt,
		)},
	)
	agent := application.NewAgent(f.client, registry,
		conversation.New(application.SystemPrompt(f.root)), f.maxSteps)
	if req.SessionID != "" && f.sessions != nil {
		s, err := f.sessions.Load(context.Background(), req.SessionID)
		if err != nil {
			return nil, fmt.Errorf("load session %q: %w", req.SessionID, err)
		}
		agent.Restore(s.Messages)
	}
	return agent, nil
}
