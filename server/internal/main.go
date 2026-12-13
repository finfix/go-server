package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"pkg/gracefulShutdown"
	fiber2 "pkg/http/fiber"
	"pkg/log/model"
	"pkg/middleware"
	"pkg/stackTrace"
	"pkg/trace"
	"server/internal/metrics"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"

	"github.com/finfix/go-server-grpc/proto"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/adaptor"
	"github.com/gofiber/fiber/v2/middleware/healthcheck"
	"github.com/gofiber/fiber/v2/middleware/pprof"
	"github.com/pressly/goose/v3"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/shopspring/decimal"

	"pkg/database/pgsql"
	grpcServer "pkg/grpc/server"
	"server/internal/utils/grpc/interceptor"

	"pkg/jwtManager"
	"pkg/log"
	"pkg/migrator"
	"pkg/panicRecover"
	"server/internal/config"
	accountEndpointGRPC "server/internal/modules/account/endpoint/grpc"
	accountEndpointMCP "server/internal/modules/account/endpoint/mcp"
	accountRepository "server/internal/modules/account/repository"
	accountService "server/internal/modules/account/service"
	accountBudgetEndpointGRPC "server/internal/modules/accountBudget/endpoint/grpc"
	accountBudgetRepository "server/internal/modules/accountBudget/repository"
	accountBudgetService "server/internal/modules/accountBudget/service"
	accountGroupEndpointGRPC "server/internal/modules/accountGroup/endpoint/grpc"
	accountGroupEndpointMCP "server/internal/modules/accountGroup/endpoint/mcp"
	accountGroupRepository "server/internal/modules/accountGroup/repository"
	accountGroupService "server/internal/modules/accountGroup/service"
	auditLogEndpointGRPC "server/internal/modules/auditLog/endpoint/grpc"
	auditLogRepository "server/internal/modules/auditLog/repository"
	auditLogService "server/internal/modules/auditLog/service"
	authEndpointGRPC "server/internal/modules/auth/endpoint/grpc"
	authService "server/internal/modules/auth/service"
	oauthEndpointHTTP "server/internal/modules/oauth/endpoint/http"
	oauthRepository "server/internal/modules/oauth/repository"
	oauthService "server/internal/modules/oauth/service"
	pendingLinkedTransferEndpointGRPC "server/internal/modules/pendingLinkedTransfer/endpoint/grpc"
	pendingLinkedTransferRepository "server/internal/modules/pendingLinkedTransfer/repository"
	pendingLinkedTransferService "server/internal/modules/pendingLinkedTransfer/service"
	pushNotificatorModel "server/internal/modules/pushNotificator/model"
	pushNotificatorService "server/internal/modules/pushNotificator/service"
	"server/internal/modules/scheduler"
	settingsEndpointGRPC "server/internal/modules/settings/endpoint/grpc"
	settingsEndpointMCP "server/internal/modules/settings/endpoint/mcp"
	settingsRepository "server/internal/modules/settings/repository"
	settingsService "server/internal/modules/settings/service"
	statisticEndpointMCP "server/internal/modules/statistic/endpoint/mcp"
	statisticService "server/internal/modules/statistic/service"
	syncEndpointGRPC "server/internal/modules/sync/endpoint/grpc"
	syncService "server/internal/modules/sync/service"
	tagEndpointGRPC "server/internal/modules/tag/endpoint/grpc"
	tagEndpointMCP "server/internal/modules/tag/endpoint/mcp"
	tagRepository "server/internal/modules/tag/repository"
	tagService "server/internal/modules/tag/service"
	"server/internal/modules/tgBot/service"
	transactionEndpointGRPC "server/internal/modules/transaction/endpoint/grpc"
	transactionRepository "server/internal/modules/transaction/repository"
	transactionService "server/internal/modules/transaction/service"
	"server/internal/modules/transactor"
	userEndpointGRPC "server/internal/modules/user/endpoint/grpc"
	userRepository "server/internal/modules/user/repository"
	userService "server/internal/modules/user/service"
	userToAccountGroupRepository "server/internal/modules/userToAccountGroup/repository"
	userToAccountGroupService "server/internal/modules/userToAccountGroup/service"
	"server/internal/utils/errors"
	mcpTransport "server/internal/utils/mcp"
	"server/internal/utils/syncNotifier"
	pgsqlMigrations "server/migrations/pgsql"
)

const version = "@{version}"
const build = "@{build}"
const buildDate = "@{buildDate}"

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {

	// Основной контекст приложения
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGINT)
	defer cancel()

	// Перехватываем возможную панику
	defer func() {
		panicRecover.PanicRecover(func(err error) {
			log.Fatal(err)
		})
	}()

	// Получаем конфиг
	conf := config.Load()

	// Получаем имя хоста
	hostname, err := os.Hostname()
	if err != nil {
		return err
	}

	// Инициализируем логгер
	if err := log.InitDefaultLogger(
		model.SystemInfo{
			Version:     version,
			Build:       build,
			ServiceName: conf.ServiceName,
			Env:         conf.Environment,
			Hostname:    hostname,
			BuildDate:   buildDate,
		},
		conf.Logger,
	); err != nil {
		return err
	}

	// Включаем отправку трейсов: спаны tracer.Start(...) в коде и серверные спаны gRPC
	stopTracing, err := trace.StartTracing(ctx, conf.Tracer, trace.ServiceInfo{
		Name:        conf.ServiceName,
		Version:     version,
		Environment: conf.Environment,
	})
	if err != nil {
		return err
	}
	// При остановке досылаем накопленные спаны
	defer stopTracing()

	// Инициализируем все синглтоны
	log.Info("Инициализируем синглтоны")
	if err = initSingletons(conf); err != nil {
		return err
	}

	// Подключаемся к базе данных
	log.Info("Подключаемся к БД")
	pgsql, err := pgsql.NewClientPgsql(ctx, conf.Pgsql)
	if err != nil {
		return err
	}
	defer func() { _ = pgsql.Close() }()

	// Запускаем миграции в базе данных
	// TODO: Подумать, как откатывать миграции при ошибках
	log.Info("Запускаем миграции")
	postgreSQLMigrator, err := migrator.NewMigrator(
		migrator.MigratorConfig{
			Migrations:      nil,
			Conn:            pgsql.DB.DB,
			EmbedMigrations: pgsqlMigrations.EmbedMigrationsPgsql,
			Dir:             "pgsql",
			Dialect:         goose.DialectPostgres,
		},
	)
	if err != nil {
		return err
	}
	if err = postgreSQLMigrator.Up(ctx); err != nil {
		return err
	}

	// Регистрируем репозитории
	transactor := transactor.NewTransactor(pgsql)
	accountGroupRepository := accountGroupRepository.NewAccountGroupRepository(pgsql)
	accountRepository := accountRepository.NewAccountRepository(pgsql)
	tagRepository := tagRepository.NewTagRepository(pgsql)
	transactionRepository := transactionRepository.NewTransactionRepository(pgsql)
	settingsRepository := settingsRepository.NewSettingsRepository(pgsql)
	userRepository := userRepository.NewUserRepository(pgsql)
	auditLogRepository := auditLogRepository.NewAuditLogRepository(pgsql)
	userToAccountGroupRepository := userToAccountGroupRepository.NewUserToAccountGroupRepository(pgsql)
	accountBudgetRepository := accountBudgetRepository.NewAccountBudgetRepository(pgsql)
	pendingLinkedTransferRepository := pendingLinkedTransferRepository.NewPendingLinkedTransferRepository(pgsql)

	// Регистрируем сервисы
	log.Info("Инициализируем Telegram-бота")
	tgBotService, err := service.NewTgBotService()
	if err != nil {
		return err
	}
	if conf.Telegram.IsEnabled {
		defer func() { _, _ = tgBotService.Bot.Close() }()
	}

	log.Info("Инициализируем сервис пушей")
	pushNotificatorService, err := pushNotificatorService.NewPushNotificatorService(conf.Notifications.Enabled, pushNotificatorModel.APNsCredentials{
		TeamID:      conf.Notifications.APNs.TeamID,
		KeyID:       conf.Notifications.APNs.KeyID,
		KeyFilePath: conf.Notifications.APNs.KeyFilePath,
	})
	if err != nil {
		return err
	}

	userToAccountGroupService := userToAccountGroupService.NewUserToAccountGroupService(
		userToAccountGroupRepository,
	)

	// Будильник активных SubscribeToSync-стримов — одна на весь процесс инстанс, используется и
	// auditLogService (пишет уведомления при TrackMutation), и syncService (подписывает стримы).
	syncNotifier := syncNotifier.New()

	auditLogService := auditLogService.NewAuditLogService(
		auditLogRepository,
		userToAccountGroupService,
		syncNotifier,
	)

	userService, err := userService.NewUserService(
		userRepository,
		transactor,
		pushNotificatorService,
		[]byte(conf.Auth.GeneralSalt),
		auditLogService,
	)
	if err != nil {
		return err
	}

	accountGroupService := accountGroupService.NewAccountGroupService(
		accountGroupRepository,
		transactor,
		userToAccountGroupService,
		auditLogService,
		userService,
	)

	accountService := accountService.NewAccountService(
		accountRepository,
		transactor,
		transactionRepository,
		userRepository,
		accountGroupService,
		userToAccountGroupService,
		auditLogService,
		userService,
	)

	accountBudgetService := accountBudgetService.NewAccountBudgetService(
		accountBudgetRepository,
		transactor,
		accountService,
		accountGroupService,
		userToAccountGroupService,
		auditLogService,
		userService,
	)

	tagService := tagService.NewTagService(
		tagRepository,
		transactor,
		userToAccountGroupService,
		accountGroupService,
		auditLogService,
		userService,
	)

	transactionService := transactionService.NewTransactionService(
		transactionRepository,
		accountRepository,
		transactor,
		tagRepository,
		userToAccountGroupService,
		accountService,
		tagService,
		auditLogService,
		userService,
	)

	settingsService := settingsService.NewSettingsService(
		settingsRepository,
		userService,
		tgBotService,
		transactor,
		auditLogService,
		settingsService.Version{
			Version: version,
			Build:   build,
		},
		settingsService.Credentials{
			CurrencyProviderAPIKey: conf.APIKeys.CurrencyProvider,
		},
	)

	refreshTokenGracePeriod, err := time.ParseDuration(conf.Auth.RefreshTokenGracePeriod)
	if err != nil {
		return errors.InternalServer.Wrap(err)
	}

	authService := authService.NewAuthService(
		userRepository,
		transactor,
		[]byte(conf.Auth.GeneralSalt),
		refreshTokenGracePeriod,
		auditLogService,
	)

	// Тупая точка правды с CRUD для требований довнесения через счета-мосты — без проверок
	// доступа/членства в группе, вся оркестрация на фронтенде.
	pendingLinkedTransferService := pendingLinkedTransferService.NewPendingLinkedTransferService(
		pendingLinkedTransferRepository,
		transactor,
		auditLogService,
		userService,
	)

	syncService := syncService.NewSyncService(
		transactor,
		userService,
		auditLogService,
		transactionService,
		accountService,
		accountGroupService,
		tagService,
		accountBudgetService,
		settingsService,
		pendingLinkedTransferService,
		syncNotifier,
	)

	log.Info("Запускаем планировщик")
	if err = scheduler.NewScheduler(settingsService).Start(ctx); err != nil {
		return err
	}

	// Настраиваем и получаем GRPC-сервер
	grpcServer := grpcServer.NewGRPCServer(&grpcServer.ServerOptions{
		UnaryInterceptors: []grpc.UnaryServerInterceptor{
			interceptor.NewErrorHandlerInterceptor().Unary(),
			interceptor.NewTimeInterceptor().Unary(),
			interceptor.NewAuthInterceptor(config.GetOpenForEveryoneMethods()).Unary(),
			interceptor.NewLoggerInterceptor().Unary(),
		},
		StreamInterceptors: []grpc.StreamServerInterceptor{
			interceptor.NewErrorHandlerInterceptor().Stream(),
			interceptor.NewTimeInterceptor().Stream(),
			interceptor.NewAuthInterceptor(config.GetOpenForEveryoneMethods()).Stream(),
			interceptor.NewLoggerInterceptor().Stream(),
		},
	})
	proto.RegisterAccountEndpointServer(grpcServer, accountEndpointGRPC.NewAccountEndpoint(accountService))
	proto.RegisterAccountGroupEndpointServer(grpcServer, accountGroupEndpointGRPC.NewAccountGroupEndpoint(accountGroupService))
	proto.RegisterTagEndpointServer(grpcServer, tagEndpointGRPC.NewTagEndpoint(tagService))
	proto.RegisterTransactionEndpointServer(grpcServer, transactionEndpointGRPC.NewTransactionEndpoint(transactionService))
	proto.RegisterUserEndpointServer(grpcServer, userEndpointGRPC.NewUserEndpoint(userService))
	proto.RegisterSettingsEndpointServer(grpcServer, settingsEndpointGRPC.NewSettingsEndpoint(settingsService))
	proto.RegisterAuthEndpointServer(grpcServer, authEndpointGRPC.NewAuthEndpoint(authService))
	proto.RegisterAuditLogEndpointServer(grpcServer, auditLogEndpointGRPC.NewAuditLogEndpoint(auditLogService))
	proto.RegisterAccountBudgetEndpointServer(grpcServer, accountBudgetEndpointGRPC.NewAccountBudgetEndpoint(accountBudgetService))
	proto.RegisterPendingLinkedTransferEndpointServer(grpcServer, pendingLinkedTransferEndpointGRPC.NewPendingLinkedTransferEndpoint(pendingLinkedTransferService))
	proto.RegisterSyncEndpointServer(grpcServer, syncEndpointGRPC.NewSyncEndpoint(syncService))

	// Создаем слушателя порта для gRPC-сервера
	grpcLn, err := net.Listen("tcp", conf.Listen.GRPC)
	if err != nil {
		return errors.InternalServer.Wrap(err)
	}
	defer func() { _ = grpcLn.Close() }()

	// Настраиваем и получаем HTTP-сервер
	httpServer, err := fiber2.GetDefaultServer(conf.ServiceName, nil)
	if err != nil {
		return err
	}

	// Настраиваем и получаем служебный HTTP-сервер
	serviceHTTPServer, err := fiber2.GetDefaultServer(conf.ServiceName, nil)
	if err != nil {
		return err
	}

	// Настраиваем служебный HTTP-сервер для pprof
	serviceHTTPServer.Use(pprof.New())

	// Настраиваем healthcheck
	serviceHTTPServer.Use(healthcheck.New(healthcheck.Config{
		Next:              nil,
		LivenessProbe:     nil,
		LivenessEndpoint:  "",
		ReadinessProbe:    fiber2.NewReadyHandler(nil),
		ReadinessEndpoint: "",
	}))

	// Настраиваем метрики
	serviceHTTPServer.Get("/metrics", adaptor.HTTPHandler(promhttp.Handler()))

	// Инициализируем эндпоинты
	httpServer.Get("/version", middleware.NewVersionHandler(version, build, buildDate, hostname)) // GET /version

	// Настраиваем MCP-сервер для агентов: отдельный порт, только чтение. Авторизация по OAuth 2.1 —
	// Authorization Server на том же хосте (/.well-known/*, /oauth/*), остальное — MCP с Bearer-JWT
	// сервера. Инструменты регистрируют модули в своих endpoint/mcp
	mcpServer := mcpTransport.NewServer(version)
	statisticEndpointMCP.Register(mcpServer, statisticService.NewStatisticService(
		transactionService,
		tagService,
		accountService,
		accountGroupService,
		userToAccountGroupService,
		settingsService,
		userService,
		accountBudgetService,
	))
	accountEndpointMCP.Register(mcpServer, accountService)
	tagEndpointMCP.Register(mcpServer, tagService)
	accountGroupEndpointMCP.Register(mcpServer, accountGroupService)
	settingsEndpointMCP.Register(mcpServer, settingsService)

	accessTokenTTL, err := time.ParseDuration(conf.Auth.AccessTokenTTL)
	if err != nil {
		return errors.InternalServer.Wrap(err)
	}
	oauthService := oauthService.NewOAuthService(
		oauthRepository.NewOAuthRepository(pgsql),
		authService,
		oauthService.Config{PublicURL: conf.MCP.PublicURL, AccessTokenTTL: accessTokenTTL, Version: version},
	)
	mcpMux := http.NewServeMux()
	oauthEndpointHTTP.NewOAuthEndpoint(oauthService).Register(mcpMux)
	mcpMux.Handle("GET "+mcpTransport.ResourceMetadataPath, mcpTransport.NewResourceMetadataHandler(conf.MCP.PublicURL))
	mcpMux.Handle("GET "+mcpTransport.ResourceMetadataPath+"/", mcpTransport.NewResourceMetadataHandler(conf.MCP.PublicURL))
	mcpMux.Handle("/", mcpTransport.NewHandler(mcpServer, conf.MCP.PublicURL, userService))
	mcpHTTPServer, err := fiber2.GetDefaultServer(conf.ServiceName, nil)
	if err != nil {
		return err
	}
	mcpHTTPServer.All("/*", adaptor.HTTPHandler(mcpMux))

	// Создаем wait группу
	eg, ctx := errgroup.WithContext(ctx)

	// Создаем горутину на запуск MCP-сервера
	eg.Go(func() error {
		log.Info(fmt.Sprintf("MCP server is listening :%v", conf.Listen.MCP))
		if err := mcpHTTPServer.Listen(conf.Listen.MCP); err != nil {
			return errors.InternalServer.Wrap(err)
		}
		return nil
	})

	// Создаем горутину на запуск HTTP-сервера
	eg.Go(func() error {
		log.Info(fmt.Sprintf("HTTP server is listening :%v", conf.Listen.HTTP))
		if err := httpServer.Listen(conf.Listen.HTTP); err != nil {
			return errors.InternalServer.Wrap(err)
		}
		return nil
	})

	// Создаем горутину на запуск служебного HTTP-сервера
	eg.Go(func() error {
		log.Info(fmt.Sprintf("service HTTP server is listening :%v", conf.Listen.ServiceHTTP))
		if err := serviceHTTPServer.Listen(conf.Listen.ServiceHTTP); err != nil {
			return errors.InternalServer.Wrap(err)
		}
		return nil
	})

	// Создаем горутину на запуск gRPC-сервера
	eg.Go(func() error {
		log.Info(fmt.Sprintf("gRPC server is listening: %v", conf.Listen.GRPC))
		if err := grpcServer.Serve(grpcLn); err != nil {
			if errors.Is(err, grpc.ErrServerStopped) {
				return nil
			}
			return errors.InternalServer.Wrap(err)
		}
		return nil
	})

	// Добавляем в группу горутину для graceful shutdown
	gracefulShutdown.AddGracefulShutdownErrGroup(eg, ctx, []*fiber.App{httpServer, serviceHTTPServer, mcpHTTPServer}, []*grpc.Server{grpcServer})

	// Ждем завершения контекста или ошибок в горутинах
	return eg.Wait()
}

func initSingletons(conf config.Config) error {

	stackTrace.Init("", true, 1)

	// Конфигурируем decimal, чтобы в JSON не было кавычек
	decimal.MarshalJSONWithoutQuotes = true

	// Инициализируем JWT-менеджер
	accessTokenTTL, err := time.ParseDuration(conf.Auth.AccessTokenTTL)
	if err != nil {
		return errors.InternalServer.Wrap(err)
	}
	refreshTokenTTL, err := time.ParseDuration(conf.Auth.RefreshTokenTTL)
	if err != nil {
		return errors.InternalServer.Wrap(err)
	}
	jwtManager.Init([]byte(conf.Auth.SigningKey), accessTokenTTL, refreshTokenTTL)

	return metrics.Init(conf.ServiceName)
}
