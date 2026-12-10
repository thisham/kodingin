// Composition root for the Figma MCP server: wire the Figma HTTP adapter into
// the application service and hand it to the MCP delivery adapter.
//
// The server is read-only and uses the stdio transport by default. Pass -http
// to serve MCP over streamable HTTP instead (useful for remote clients).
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
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/thisham/kodingin/internal/application"
	figmaadapter "github.com/thisham/kodingin/internal/infrastructure/figma"
	interfaces "github.com/thisham/kodingin/internal/interfaces/mcp"
	"github.com/thisham/kodingin/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "figma-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	addr := flag.String("http", "", "serve MCP over streamable HTTP at this address instead of stdio (e.g. 127.0.0.1:8080)")
	baseURL := flag.String("base-url", envOr("FIGMA_API_URL", figmaadapter.DefaultBaseURL), "Figma REST API root")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("figma-mcp v" + strings.TrimSpace(version.Current))
		return nil
	}
	token := strings.TrimSpace(os.Getenv("FIGMA_API_KEY"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("FIGMA_ACCESS_TOKEN"))
	}
	if token == "" {
		return errors.New("FIGMA_API_KEY (or FIGMA_ACCESS_TOKEN) is not set; create a personal access token in Figma Settings → Security")
	}
	if *addr != "" && strings.HasPrefix(*addr, ":") {
		return errors.New("-http must bind to a specific address (e.g. 127.0.0.1:8080), not all interfaces")
	}

	repo := figmaadapter.New(*baseURL, token)
	service := application.NewFigmaService(repo)
	figmaServer := interfaces.NewFigmaServer(service)

	// MCP stdio uses stdin/stdout, so all diagnostics must go to stderr.
	log.SetOutput(os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *addr == "" {
		return figmaServer.Server().Run(ctx, &mcp.StdioTransport{})
	}
	return serveHTTP(ctx, *addr, figmaServer.Server())
}

func serveHTTP(ctx context.Context, addr string, server *mcp.Server) error {
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, SessionTimeout: 10 * time.Minute})
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- httpServer.ListenAndServe() }()
	log.Printf("figma-mcp listening on http://%s/mcp", addr)
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdown)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve MCP: %w", err)
	}
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
