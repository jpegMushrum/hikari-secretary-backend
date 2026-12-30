package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/adminapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/botapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/mascotapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/adapters/memberapi"
	eventspostgres "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/events/adapters/postgres"
	eventsapp "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/events/application"
	interactionspostgres "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/interactions/adapters/postgres"
	interactionsapp "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/interactions/application"
	deepseek "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/learningcontent/adapters/deepseek"
	learningpostgres "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/learningcontent/adapters/postgres"
	learningapp "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/learningcontent/application"
	mascotpg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/mascot/adapters/postgres"
	peoplepostgres "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/people/adapters/postgres"
	peopleapp "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/people/application"
	publishingpostgres "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/adapters/postgres"
	publishingapp "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/application"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/modules/publishing/domain"
	santapg "github.com/jpegMushrum/hikari-secretary-backend/internal/modules/santa/adapters/postgres"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/config"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/database"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/httpapi"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/mascotmedia"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/publicationmedia"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/serviceauth"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramauth"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/telegramemoji"
	"github.com/jpegMushrum/hikari-secretary-backend/internal/platform/webauth"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if len(os.Args) > 1 {
		if err := runSeasonCommand(os.Args[1:], logger); err != nil {
			logger.Error("season command failed", "error", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := config.Load()
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("database connection failed", "error", err)
		os.Exit(1)
	}
	defer pool.Close()
	peopleService := peopleapp.NewService(peoplepostgres.NewRepository(pool))
	interactionService := interactionsapp.NewService(interactionspostgres.NewRepository(pool))
	eventsService := eventsapp.NewService(eventspostgres.NewRepository(pool))
	publishingService := publishingapp.NewService(publishingpostgres.NewRepository(pool))
	santaService := santapg.NewRepository(pool, slices.Sorted(maps.Keys(cfg.AdminTelegramIDs)))
	var aiService *learningapp.Service
	location, err := time.LoadLocation(cfg.AI.Timezone)
	if err != nil {
		logger.Error("invalid AI timezone", "error", err)
		os.Exit(1)
	}
	if cfg.AI.Enabled {
		provider := deepseek.NewProvider(cfg.AI.APIKey, cfg.AI.Model, cfg.AI.BaseURL, cfg.AI.Timeout, cfg.AI.QuestionCount, cfg.AI.VocabularyCount, cfg.AI.GrammarCount)
		repository := learningpostgres.NewRepository(pool)
		aiService = learningapp.NewService(provider, repository, domain.Target{Key: cfg.AI.Target.Key, Name: cfg.AI.Target.Name, Destination: cfg.AI.Target.Destination, MessageThreadID: cfg.AI.Target.MessageThreadID}, cfg.AI.QuestionCount, cfg.AI.VocabularyCount, cfg.AI.GrammarCount)
		creator := int64(0)
		for id := range cfg.AdminTelegramIDs {
			if creator == 0 || id < creator {
				creator = id
			}
		}
		go learningapp.NewWorker(repository, aiService, location, cfg.AI.PublishTime, creator, cfg.AI.MaxAttempts, cfg.AI.Timeout, logger).Run(ctx)
		logger.Info("AI learning content enabled", "target", cfg.AI.Target.Key, "automatic", cfg.AI.PublishTime != "")
	} else if err := learningpostgres.NewRepository(pool).FailUnavailableManualGenerations(ctx); err != nil {
		logger.Error("release publications awaiting disabled generator", "error", err)
		os.Exit(1)
	}
	if err := publishingService.RecoverInterruptedDeliveries(ctx); err != nil {
		logger.Error("recover interrupted publication deliveries", "error", err)
		os.Exit(1)
	}

	go runSantaReminderScheduler(ctx, santaService, logger)
	mascotRepo := mascotpg.NewRepository(pool)
	mascot := &mascotapi.Handler{Repo: mascotRepo}
	if _, err := publicationmedia.Storage(); err != nil {
		logger.Error("invalid announcement storage configuration", "error", err)
		os.Exit(1)
	}
	store, err := mascotmedia.FromEnv()
	if err != nil {
		logger.Error("invalid mascot storage configuration", "error", err)
		os.Exit(1)
	}
	if store != nil {
		mascot.Objects = store
		go cleanMascotUploads(ctx, mascotRepo, store, logger)
	}
	localBrowser := cfg.Environment == "development" && cfg.TelegramBotToken == "local-miniapp-only-not-a-telegram-token"
	var emoji *telegramemoji.Resolver
	if !localBrowser {
		emoji = telegramemoji.New(cfg.TelegramBotToken)
	}
	buildRouter := func(dev bool) http.Handler {
		admins := cfg.AdminTelegramIDs
		if dev {
			admins = maps.Clone(admins)
			admins[123456789] = struct{}{} // The isolated local gateway signs this synthetic account.
		}
		return httpapi.NewRouter(
			pool,
			telegramauth.NewValidator(cfg.TelegramBotToken, cfg.TelegramInitDataMaxAge),
			admins,
			serviceauth.NewValidator(cfg.BotServiceToken),
			peopleService,
			botapi.NewRouter(pool, interactionService, publishingService, botapi.RouterOptions{AI: aiService, FirstVisitAdminUsername: cfg.FirstVisitAdminUsername}),
			memberapi.NewSeasonalRouter(pool, santaService, mascot, memberapi.RouterOptions{
				FirstVisitAdminUsername: cfg.FirstVisitAdminUsername,
				SupportAdminUsername:    cfg.SupportAdminUsername,
				WebBotUsername:          cfg.Web.BotUsername,
				ReminderOptions:         cfg.ReminderOptions,
				ServeEmoji:              emoji.Serve,
			}),
			(&adminapi.Management{Pool: pool, Mascot: mascot, Santa: santaService, ServeEmoji: emoji.Serve, LocalBrowser: dev, Publications: publishingService, AIEnabled: cfg.AI.Enabled,
				AIAutomationConfigured: cfg.AI.Enabled && cfg.AI.PublishTime != "", AILocation: location, AIPublishTime: cfg.AI.PublishTime}).Router(adminapi.NewRouter(eventsService)),
		)
	}
	router := buildRouter(localBrowser)
	if localBrowser {
		mux := http.NewServeMux()
		mux.Handle("GET /internal/dev/santa-notifications/{telegram_id}", localSantaInbox(pool, cfg.BotServiceToken))
		mux.Handle("/", router)
		router = mux
	}
	if cfg.Web.Origin != "" {
		browser := &webauth.Handler{Origin: cfg.Web.Origin, Pool: pool, People: peopleService, Logger: logger}
		if cfg.Web.ClientID != "" {
			browser.Provider = webauth.NewTelegramProvider(cfg.Web.ClientID, cfg.Web.ClientSecret, cfg.Web.Origin+webauth.CallbackPath, cfg.Web.LocalTLS12, logger)
		} else {
			logger.Warn("Telegram browser login is not configured")
		}
		webAPI := router
		if localBrowser {
			webAPI = buildRouter(false)
		}
		router = browser.Route(webAPI, router)
		go browser.Cleanup(ctx, logger)
	}
	server := &http.Server{
		Addr:              cfg.HTTPAddress,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// Manual AI generation can legitimately take up to the configured
		// provider timeout. Keep the HTTP connection alive for that operation.
		WriteTimeout:   120 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	errorsCh := make(chan error, 1)
	go func() {
		logger.Info("HTTP server started", "address", cfg.HTTPAddress, "environment", cfg.Environment)
		errorsCh <- server.ListenAndServe()
	}()

	select {
	case err := <-errorsCh:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP server stopped unexpectedly", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
		os.Exit(1)
	}

	if err := <-errorsCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("HTTP server stopped with an error", "error", err)
		os.Exit(1)
	}

	logger.Info("HTTP server stopped")
}
