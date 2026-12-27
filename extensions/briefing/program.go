//persona:layer application
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed l10n/en.json
var english []byte

//go:embed l10n/zh-Hans.json
var chinese []byte

//go:embed l10n/ja.json
var japanese []byte

var Locales = map[string][]byte{"en": english, "zh-Hans": chinese, "ja": japanese}

func prepareMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /prepare", func(out http.ResponseWriter, req *http.Request) {
		body := req.Body
		if body == nil {
			body = http.NoBody
		}
		facts, err := decodeSnapshot(http.MaxBytesReader(out, body, maxPrepareBodyBytes))
		if err != nil {
			out.WriteHeader(http.StatusBadRequest)
			return
		}
		raw, err := json.Marshal(prepare(facts))
		if err != nil {
			out.WriteHeader(http.StatusInternalServerError)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_, _ = out.Write(append(raw, '\n'))
	})
	return mux
}

func Program() ext.Program {
	return ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: bytes.Clone(manifest),
		HTTP:     prepareMux(),
	}
}

func programFromAuthorManifest(raw []byte) ext.Program {
	packaged := packagedManifest(raw)
	meta := mustManifestMetadata(packaged)
	return ext.Program{
		ID:       meta.ID,
		Version:  meta.Version,
		Manifest: packaged,
		HTTP:     prepareMux(),
	}
}

func removeStaleSocket(socket string) error {
	info, err := os.Lstat(socket)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("extension HTTP socket path %q is not a socket", socket)
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(manifest)
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	socket := ext.Env().Socket
	if strings.TrimSpace(socket) == "" {
		return errors.New("missing extension HTTP socket")
	}
	// Keep signal trapping active until in-flight HTTP requests finish draining;
	// only cancel the child context on shutdown.
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(sigCtx, os.Stdin, os.Stdout, socket, Program())
}

func run(ctx context.Context, in io.Reader, out io.Writer, socket string, program ext.Program) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(socket) == "" {
		return errors.New("missing extension HTTP socket")
	}
	if err := removeStaleSocket(socket); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	serveHTTP, err := ext.BindHTTP(runCtx, socket, program.HTTP)
	if err != nil {
		return err
	}
	return coordinateRun(runCtx, cancel, serveHTTP, func(rpcCtx context.Context) error {
		return ext.Serve(rpcCtx, in, out, program)
	})
}

func coordinateRun(runCtx context.Context, cancel context.CancelFunc, serveHTTP func() error, serveRPC func(context.Context) error) error {
	httpDone := make(chan error, 1)
	go func() {
		httpDone <- serveHTTP()
		cancel()
	}()
	rpcDone := make(chan error, 1)
	go func() {
		rpcDone <- serveRPC(runCtx)
	}()
	var rpcErr error
	rpcReceived := false
	select {
	case <-runCtx.Done():
	case err := <-rpcDone:
		rpcReceived = true
		if !errors.Is(err, io.EOF) {
			rpcErr = err
		}
	}
	cancel()
	httpErr := <-httpDone
	if !rpcReceived {
		select {
		case err := <-rpcDone:
			if !errors.Is(err, io.EOF) {
				rpcErr = err
			}
		default:
		}
	}
	return errors.Join(rpcErr, httpErr)
}
