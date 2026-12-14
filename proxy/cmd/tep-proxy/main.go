package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"tep-proxy/internal/analyze"
	"tep-proxy/internal/capture"
	"tep-proxy/internal/cli"
	"tep-proxy/internal/config"
	"tep-proxy/internal/events"
	"tep-proxy/internal/groundtruth"
	"tep-proxy/internal/proxy"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "analyze" || os.Args[1] == "captures") {
		os.Exit(cli.Run(os.Args[1:], cli.Deps{
			Getenv:              os.Getenv,
			NewGroundTruth:      func(key string) analyze.GroundTruth { return groundtruth.New(key) },
			GroundTruthEndpoint: groundtruth.DefaultEndpoint,
		}, os.Stdin, os.Stdout, os.Stderr))
	}
	cfg, err := config.Load(os.Args[1:], os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	level := slog.LevelInfo
	if cfg.Debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	log.Info("tep-proxy starting (observe mode)", "config", cfg.String())

	var (
		em   *events.Emitter
		sink proxy.Sink
	)
	if cfg.EmitEvents {
		em = events.NewEmitter(events.Options{
			ServerURL: cfg.ServerURL, APIKey: cfg.APIKey, BatchSize: cfg.BatchSize, FlushInterval: cfg.FlushInterval,
			QueueSize: cfg.QueueSize, RetryMax: cfg.RetryMax, RetryBase: cfg.RetryBase, Log: log,
		})
		sink = em
	}
	p, err := proxy.New(cfg, sink, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(2)
	}
	if cfg.CaptureDir != "" {
		cw, err := capture.Open(capture.Options{Dir: cfg.CaptureDir, MaxBytes: int64(cfg.CaptureMaxMB) << 20, Redact: cfg.CaptureRedact,
			AllowInRepo: cfg.CaptureAllowInRepo, Log: log})
		if err != nil {
			fmt.Fprintln(os.Stderr, "capture:", err)
			os.Exit(2)
		}
		defer cw.Close()
		p.WithCapture(cw)
		warn := func() {
			log.Warn("CAPTURE MODE IS ON: requests and responses are being recorded to local disk, including source code, file "+
				"contents and any secrets redaction misses. Only record your own sessions or data you have permission to record. "+
				"Nothing is uploaded. Delete recordings with `tep-proxy captures delete`.", "dir", cw.Dir(), "redact", cfg.CaptureRedact, "cap_mb", cfg.CaptureMaxMB)
		}
		warn()
		go func() {
			for range time.Tick(time.Hour) {
				warn()
			}
		}()
	}
	srv := &http.Server{Addr: cfg.Listen, Handler: p, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server error", "err", err)
		os.Exit(1)
	}
	if em != nil {
		fctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		em.Close(fctx)
		log.Info("events", "sent", em.Sent.Load(), "failed", em.Failed.Load(), "dropped", em.Dropped.Load())
	}
}
