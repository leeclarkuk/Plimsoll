package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"

	"github.com/leeclarkuk/Lift/pkg/ingest"

	"github.com/leeclarkuk/Plimsoll/internal/controller"
	"github.com/leeclarkuk/Plimsoll/internal/version"
)

// runController runs the status controller and the admission webhook.
func runController(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("controller", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var live ingest.LiveOptions
	fs.StringVar(&live.Kubeconfig, "kubeconfig", "", "kubeconfig file")
	fs.StringVar(&live.Context, "context", "", "kubeconfig context")
	fs.BoolVar(&live.InCluster, "in-cluster", false, "use the pod's service account")
	resync := fs.Duration("resync", 30*time.Second, "recheck every Agent at least this often")
	addr := fs.String("webhook-addr", ":9443", "webhook listen address; empty disables the webhook")
	certDir := fs.String("cert-dir", "/certs", "directory holding tls.crt and tls.key for the webhook")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	cfg, label, err := ingest.RESTConfig(live)
	if err != nil {
		fmt.Fprintln(stderr, "plimsoll:", err)
		return 1
	}
	cfg.UserAgent = "plimsoll"
	// A check lists about 25 kinds; client-go's default of 5 QPS would make
	// each admission review take seconds.
	cfg.QPS, cfg.Burst = 50, 100
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		fmt.Fprintln(stderr, "plimsoll:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	c := &controller.Controller{Client: client, Label: label, Resync: *resync, Log: log}
	errc := make(chan error, 1)
	if *addr != "" {
		mux := http.NewServeMux()
		mux.Handle("/validate-agent", &controller.Webhook{Load: c.Load, Shown: 3})
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
		srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			log.Info("webhook listening", "addr", *addr)
			err := srv.ListenAndServeTLS(filepath.Join(*certDir, "tls.crt"), filepath.Join(*certDir, "tls.key"))
			if !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
		defer func() {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(sctx)
		}()
	}
	go c.Run(ctx)
	log.Info("controller started", "version", version.Version, "commit", version.Commit, "cluster", label, "resync", resync.String())
	select {
	case <-ctx.Done():
		return 0
	case err := <-errc:
		fmt.Fprintln(stderr, "plimsoll: webhook:", err)
		return 1
	}
}
