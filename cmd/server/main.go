package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/shuttumani/shuttumani-s2s/internal/api"
	"github.com/shuttumani/shuttumani-s2s/internal/auth"
	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/llm"
	"github.com/shuttumani/shuttumani-s2s/internal/monitoring"
	"github.com/shuttumani/shuttumani-s2s/internal/pipeline"
	"github.com/shuttumani/shuttumani-s2s/internal/session"
	"github.com/shuttumani/shuttumani-s2s/internal/stt"
	"github.com/shuttumani/shuttumani-s2s/internal/tts"
	"github.com/shuttumani/shuttumani-s2s/internal/websocket"
)

func main() {
	defaultCfg := os.Getenv("SHUTTUMANI_CONFIG")
	if defaultCfg == "" {
		defaultCfg = "config.yaml"
	}
	cfgPath := flag.String("config", defaultCfg, "path to config.yaml")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		slog.Error("failed to load configuration", "err", err)
		os.Exit(1)
	}

	logger := monitoring.NewLogger(cfg.Server.LogLevel, cfg.Server.LogFormat)
	metrics := monitoring.NewMetrics()

	authenticator := auth.NewAuthenticator(
		cfg.Auth.Enabled,
		cfg.Auth.APIKeys,
		cfg.Auth.AllowQueryKeyWS,
		cfg.Auth.AllowedOrigins,
		cfg.Auth.RateLimitRPM,
		cfg.Auth.RateLimitBurst,
	)

	sttClient := stt.NewClient(cfg.STT, cfg.VAD, logger, metrics)
	llmClient := llm.NewClient(cfg.LLM, logger, metrics)
	ttsClient := tts.NewClient(cfg.TTS, logger, metrics)
	sessions := session.NewStore(cfg, metrics)
	engine := pipeline.NewEngine(cfg, sttClient, llmClient, ttsClient, metrics, logger)
	wsHandler := websocket.NewHandler(cfg, authenticator, sessions, engine, sttClient, logger)
	apiServer := api.NewServer(cfg, authenticator, sttClient, llmClient, ttsClient, metrics, logger, wsHandler)

	// Start persistent workers eagerly in background so /health is responsive immediately
	// and /ready flips to 200 once models and llama-server are ready.
	bootCtx, cancelBoot := context.WithCancel(context.Background())
	defer cancelBoot()

	go func() {
		if err := llmClient.Start(bootCtx); err != nil {
			logger.Warn("managed llm start failed", "err", err)
		}
	}()
	go func() {
		if err := ttsClient.Start(bootCtx); err != nil {
			logger.Warn("edge-tts worker start failed (will retry on demand)", "err", err)
		}
	}()
	go func() {
		if err := sttClient.Start(bootCtx); err != nil {
			logger.Warn("sherpa-stt worker start failed (will retry on demand)", "err", err)
		}
	}()

	httpServer := &http.Server{
		Addr:         cfg.Addr(),
		Handler:      apiServer.Routes(),
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
		IdleTimeout:  cfg.Server.IdleTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("shuttumani-s2s listening",
			"addr", cfg.Addr(),
			"voice", cfg.TTS.DefaultVoice,
			"opus_bitrate", cfg.Audio.OpusBitrate,
			"llm_url", cfg.LLM.BaseURL,
		)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		logger.Info("shutting down gracefully", "signal", sig.String())
	case err := <-errCh:
		logger.Error("http server error", "err", err)
	}

	cancelBoot()
	shutdownTimeout := cfg.Server.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = 15 * time.Second
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	_ = httpServer.Shutdown(shutdownCtx)
	sessions.Close()
	_ = ttsClient.Close()
	_ = sttClient.Close()
	_ = llmClient.Close()
	logger.Info("shuttumani-s2s stopped")
}
