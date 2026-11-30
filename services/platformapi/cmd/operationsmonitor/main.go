package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	adminaccess "github.com/Techshrr/GoJet/internal/admin"
	"github.com/Techshrr/GoJet/internal/links"
	"github.com/Techshrr/GoJet/internal/logging"
	"github.com/Techshrr/GoJet/internal/releaseinfo"
	"github.com/Techshrr/GoJet/internal/trust"
)

func main() {
	if releaseinfo.Print(os.Args[1:], "operationsmonitor", os.Stdout) {
		return
	}
	if releaseinfo.PrintUpgradeCapabilities(os.Args[1:], "operationsmonitor", os.Stdout) {
		return
	}
	once := flag.Bool("once", false, "run one operationsmonitor iteration, then exit")
	restore := flag.Bool("restore-risk-projections", false, "rebuild durable destination-risk projections without processing jobs")
	flag.Parse()
	if flag.NArg() != 0 || (*restore && *once) {
		os.Exit(1)
	}
	logger := logging.New(os.Stdout, "operationsmonitor")

	dsn := strings.TrimSpace(os.Getenv("GOJET_MYSQL_DSN"))
	redisAddr := strings.TrimSpace(os.Getenv("GOJET_REDIS_ADDR"))
	providerName := strings.TrimSpace(os.Getenv("GOJET_RISK_PROVIDER_NAME"))
	providerEndpoint := strings.TrimSpace(os.Getenv("GOJET_RISK_PROVIDER_ENDPOINT"))
	policyVersion := strings.TrimSpace(os.Getenv("GOJET_RISK_POLICY_VERSION"))
	if dsn == "" || redisAddr == "" || policyVersion == "" || (!*restore && (providerName == "" || providerEndpoint == "")) {
		logger.Error("required operationsmonitor configuration missing",
			"mysql_dsn_present", dsn != "",
			"redis_addr_present", redisAddr != "",
			"provider_name_present", providerName != "",
			"provider_endpoint_present", providerEndpoint != "",
			"policy_version_present", policyVersion != "")
		os.Exit(1)
	}

	redisDB := 0
	if raw := strings.TrimSpace(os.Getenv("GOJET_REDIS_DB")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 0 {
			logger.Error("invalid GOJET_REDIS_DB")
			os.Exit(1)
		}
		redisDB = parsed
	}

	db, err := links.OpenMySQL(dsn)
	if err != nil {
		logger.Error("operationsmonitor database unavailable")
		os.Exit(1)
	}
	defer db.Close()
	pingCtx, pingCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := db.PingContext(pingCtx); err != nil {
		pingCancel()
		logger.Error("operationsmonitor database unavailable")
		os.Exit(1)
	}
	pingCancel()

	redisClient := links.NewRedisClient(redisAddr, os.Getenv("GOJET_REDIS_PASSWORD"), redisDB)
	defer redisClient.Close()
	runtimeRisk := links.NewRedisRiskStore(redisClient)
	redisCtx, redisCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := runtimeRisk.Ping(redisCtx); err != nil {
		redisCancel()
		logger.Error("operationsmonitor Redis unavailable")
		os.Exit(1)
	}
	redisCancel()

	allowTTL := durationEnv("GOJET_RISK_ALLOW_TTL", 15*time.Minute, time.Minute, 24*time.Hour, logger)
	projectionTTL := durationEnv("GOJET_RISK_PROJECTION_TTL", 5*time.Minute, time.Second, 24*time.Hour, logger)
	if *restore {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		projector := &trust.RiskProjector{Store: trust.NewStore(db), Runtime: runtimeRisk,
			PolicyVersion: policyVersion, MaxTTL: projectionTTL, BatchSize: 100}
		result, err := projector.Rebuild(ctx, 100000)
		if err != nil {
			logger.Error("risk projection restore incomplete")
			os.Exit(1)
		}
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			os.Exit(1)
		}
		return
	}
	interval := durationEnv("GOJET_OPSMONITOR_INTERVAL", 2*time.Second, 250*time.Millisecond, time.Minute, logger)
	leaseTTL := durationEnv("GOJET_RISK_LEASE_TTL", 2*time.Minute, time.Second, 15*time.Minute, logger)
	retryBase := durationEnv("GOJET_RISK_RETRY_BASE", 2*time.Second, 0, time.Minute, logger)

	workerID := strings.TrimSpace(os.Getenv("GOJET_OPSMONITOR_WORKER_ID"))
	if workerID == "" {
		hostname, _ := os.Hostname()
		workerID = "operationsmonitor-" + strings.TrimSpace(hostname)
	}
	if workerID == "operationsmonitor-" {
		workerID = "operationsmonitor-local"
	}

	store := trust.NewStore(db)
	policy := trust.DestinationPolicy{
		Version:           policyVersion,
		RequiredProviders: []string{providerName},
		AllowTTL:          allowTTL,
	}
	processor := &trust.ProviderPolicyProcessor{
		Store:             store,
		Provider:          trust.SemanticProviderClient{Name: providerName, Endpoint: providerEndpoint, HTTPClient: trust.NewSemanticProviderHTTPClient(providerEndpoint)},
		Policy:            policy,
		ActorID:           workerID,
		LocalSafetyPassed: true,
	}
	worker, err := trust.NewRiskWorker(store, processor, workerID)
	if err != nil {
		logger.Error("operationsmonitor risk worker initialization failed")
		os.Exit(1)
	}
	worker.LeaseTTL = leaseTTL
	worker.RetryBase = retryBase
	projector := &trust.RiskProjector{
		Store:         store,
		Runtime:       runtimeRisk,
		PolicyVersion: policyVersion,
		MaxTTL:        projectionTTL,
		BatchSize:     100,
	}

	var webhookAuthority *adminaccess.WorkspaceWebhookAuthority
	if os.Getenv("GOJET_WEBHOOK_DELIVERY_ENABLED") == "1" {
		keyID := strings.TrimSpace(os.Getenv("GOJET_WEBHOOK_SECRET_KEY_ID"))
		keyHex := strings.TrimSpace(os.Getenv("GOJET_WEBHOOK_SECRET_KEY_HEX"))
		if keyID == "" {
			keyID = strings.TrimSpace(os.Getenv("GOJET_ADMIN_TOTP_KEY_ID"))
		}
		if keyHex == "" {
			keyHex = strings.TrimSpace(os.Getenv("GOJET_ADMIN_TOTP_KEY_HEX"))
		}
		key, decodeErr := hex.DecodeString(keyHex)
		if decodeErr != nil || len(key) != 32 || keyID == "" {
			logger.Error("webhook delivery secret-key configuration invalid")
			os.Exit(1)
		}
		cipher, cipherErr := adminaccess.NewSecretCipher(keyID, key)
		if cipherErr != nil {
			logger.Error("webhook delivery secret-key initialization failed")
			os.Exit(1)
		}
		webhookAuthority, err = adminaccess.NewWorkspaceWebhookAuthority(db, redisClient, cipher, nil, nil)
		if err != nil {
			logger.Error("operationsmonitor webhook authority initialization failed")
			os.Exit(1)
		}
	}

	if webhookAuthority != nil {
		webhookAuthority.Logger = logger
	}

	runIteration := func(ctx context.Context) error {
		_, reconcileErr := store.ReconcileDestinationScans(ctx, policyVersion, workerID, time.Now().UTC(), 100)
		if reconcileErr != nil { logger.Warn("operationsmonitor scan reconciliation failed") }
		worked, iterationErr := worker.RunOnce(ctx)
		if iterationErr == nil { iterationErr = reconcileErr }
		if iterationErr != nil {
			logger.Warn("operationsmonitor risk iteration failed", "worked", worked)
		}
		projected, projectionErr := projector.RunOnce(ctx)
		if projectionErr != nil {
			logger.Warn("operationsmonitor projection iteration failed")
			if iterationErr == nil {
				iterationErr = projectionErr
			}
		}
		webhookWorked := false
		if webhookAuthority != nil {
			if _, queueErr := webhookAuthority.QueueLinkEvents(ctx, 100); queueErr != nil {
				logger.Warn("operationsmonitor webhook event reconciliation failed")
				if iterationErr == nil {
					iterationErr = queueErr
				}
			}
			var webhookErr error
			webhookWorked, webhookErr = webhookAuthority.RunDeliveryOnce(ctx, time.Now().UTC())
			if webhookErr != nil {
				logger.Warn("operationsmonitor webhook iteration failed", "worked", webhookWorked)
				if iterationErr == nil {
					iterationErr = webhookErr
				}
			}
		}
		if worked || projected > 0 || webhookWorked {
			logger.Info("operationsmonitor iteration", "risk_worked", worked, "projected", projected, "webhook_worked", webhookWorked)
		}
		return iterationErr
	}

	if *once {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := runIteration(ctx); err != nil {
			os.Exit(1)
		}
		return
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	logger.Info("operationsmonitor started", "trust_service_id", trust.OperationsMonitorServiceID, "interval", interval.String(), "webhook_delivery_enabled", webhookAuthority != nil)
	for {
		_ = runIteration(ctx)
		select {
		case <-ctx.Done():
			logger.Info("operationsmonitor stopped")
			return
		case <-ticker.C:
		}
	}
}

func durationEnv(name string, fallback, minimum, maximum time.Duration, logger *slog.Logger) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed < minimum || parsed > maximum {
		logger.Error("invalid duration configuration", "name", name)
		os.Exit(1)
	}
	return parsed
}
