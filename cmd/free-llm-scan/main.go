// free-llm-scan: Free model discovery and catalog management.
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/scan"
)

var (
	cfgFile     string
	catalogPath string
)

// loadConfig loads the config and applies the --catalog override.
// Writers always write to the configured path; CatalogReadPath handles
// legacy fallback on the read side so users migrate naturally.
func loadConfig() (*config.Config, error) {
	cfg, err := config.Load(cfgFile)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	if catalogPath != "" {
		cfg.Catalog.Path = catalogPath
	}
	return cfg, nil
}

// loadCatalogForRead loads the catalog for read operations (probe, refresh, export),
// applying the legacy fallback only when the configured path is the default one.
func loadCatalogForRead(cfg *config.Config) (*catalog.Catalog, error) {
	readPath := config.CatalogReadPath(cfg.Catalog.Path, cfgFile)
	return catalog.Load(readPath)
}

func main() {
	root := &cobra.Command{
		Use:   "free-llm-scan",
		Short: "Discover and manage free LLM model catalog",
	}
	root.PersistentFlags().StringVarP(&cfgFile, "config", "c", "", "config file path")
	root.PersistentFlags().StringVar(&catalogPath, "catalog", "", "catalog.json path (overrides catalog.path in config)")

	root.AddCommand(
		updateCmd(),
		probeCmd(),
		refreshLLMCmd(),
		exportMDCmd(),
	)

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// updateCmd scans all enabled providers and writes catalog.json.
func updateCmd() *cobra.Command {
	var allProviders, noEnrich bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Scan all enabled providers and update catalog.json",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}

			// The catalog in use until now: the bundled one before the first
			// update. Its blocklist and the entries of providers that return
			// nothing are carried over.
			existing, _ := loadCatalogForRead(cfg)

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()

			providers := cfg.Providers
			if allProviders {
				// Discovery is read-only, so scan providers that are off for routing too.
				providers = make([]config.ProviderConfig, len(cfg.Providers))
				copy(providers, cfg.Providers)
				for i := range providers {
					providers[i].Enabled = true
				}
			}

			if err := checkScanTargets(providers); err != nil {
				return err
			}

			dispatcher := scan.NewDispatcher()
			cat, err := dispatcher.ScanAll(ctx, providers)
			if err != nil {
				return fmt.Errorf("scanning providers: %w", err)
			}

			// Carry forward the blocklist from the previous catalog.
			if existing != nil {
				cat.Blocklist = existing.Blocklist
			}
			cat.FilterBlocklisted()

			if kept := cat.KeepUnscanned(existing); len(kept) > 0 {
				log.Printf("scan: no results from %v — kept their previous entries", kept)
			}

			// Correlate cross-provider families. Without the family table
			// every model falls back to a loose name key.
			if err := models.LoadFamilies(config.FindDataFile("families.yaml", cfgFile)); err != nil {
				log.Printf("families.yaml not found or invalid: %v (grouping by model name)", err)
			}
			correlated := scan.Correlate(cat.Entries)
			log.Printf("scan: found %d model families across %d entries", len(correlated), len(cat.Entries))

			if !enrichCatalog(ctx, cat.Entries, noEnrich) {
				scan.KeepDetails(cat.Entries, existing)
			}

			if err := catalog.Save(cat, cfg.Catalog.Path); err != nil {
				return fmt.Errorf("saving catalog: %w", err)
			}
			log.Printf("scan: wrote %d entries to %s", len(cat.Entries), cfg.Catalog.Path)

			if err := catalog.PushAfterScan(cfg.Catalog.Path, catalog.GitSyncConfig(cfg.Catalog.GitSync)); err != nil {
				log.Printf("gitsync: push failed (non-fatal): %v", err)
			}
			return nil
		},
	}
	// Always on since v0.1.24; accepted so that existing scripts keep working.
	cmd.Flags().Bool("keep-unscanned", true, "no effect: previous entries are always kept")
	_ = cmd.Flags().MarkHidden("keep-unscanned")
	cmd.Flags().BoolVar(&allProviders, "all-providers", false,
		"also scan providers disabled in the config (some catalogs need no API key)")
	cmd.Flags().BoolVar(&noEnrich, "no-enrich", false,
		"skip filling missing context windows and capabilities from models.dev (offline or air-gapped scans)")
	return cmd
}

// enrichFn fills missing context windows and capabilities; a variable so
// tests can check that --no-enrich never reaches the network.
var enrichFn = scan.EnrichFromModelsDev

// enrichCatalog fills missing context windows from models.dev (SST's public
// model database): providers whose /models listing carries no context length
// (ModelScope, …) would otherwise stay at 0, and their models deprioritised
// as unknown-window last resorts. Matching is conservative — the model-name
// segment (the part of the ID after the namespace) must exist in models.dev;
// unmatched entries stay 0. Tool-calling and image-input support are filled
// into entry metadata the same way (see scan.FillCapabilities). It reports
// whether models.dev answered: an outage never fails the scan, and skip
// (--no-enrich) does not ask.
func enrichCatalog(ctx context.Context, entries []catalog.CatalogEntry, skip bool) bool {
	if skip {
		log.Printf("enrich: skipped (--no-enrich) — keeping known details")
		return false
	}
	res, err := enrichFn(ctx, nil, entries)
	if err != nil {
		log.Printf("enrich: models.dev unavailable (non-fatal), keeping known details: %v", err)
		return false
	}
	log.Printf("enrich: filled from models.dev: %d context windows, %d tool-calling, %d image-input",
		res.ContextWindows, res.ToolCall, res.Vision)
	return true
}

// checkScanTargets refuses a scan that cannot find anything, instead of
// writing an empty catalog and reporting success (issue #1). No providers at
// all means no config was found; providers that are all disabled can still be
// scanned with --all-providers.
func checkScanTargets(providers []config.ProviderConfig) error {
	if len(providers) == 0 {
		return fmt.Errorf("no providers configured: no config.yaml was found in ., " +
			"$XDG_CONFIG_HOME/free-llm-proxy-router or configs/, and no bundled config.example.yaml next to the binary. " +
			"Run `bash scripts/setup.sh`, or pass `-c path/to/config.yaml`")
	}
	for _, p := range providers {
		if p.Enabled {
			return nil
		}
	}
	return fmt.Errorf("all %d providers are disabled in the config: enable some, "+
		"or run `free-llm-scan update --all-providers` (discovery is read-only)", len(providers))
}

// probeCmd probes models that need reverification.
func probeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "probe",
		Short: "Probe models flagged as needing reverification",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			cat, err := loadCatalogForRead(cfg)
			if err != nil {
				return fmt.Errorf("loading catalog: %w", err)
			}

			pending := catalog.PendingReverification(cat)
			if len(pending) == 0 {
				log.Printf("probe: no models need reverification")
				return nil
			}
			log.Printf("probe: checking %d models...", len(pending))

			prober := &scan.Prober{Client: &http.Client{Timeout: 20 * time.Second}}
			ctx := context.Background()
			updated := 0
			for _, e := range pending {
				// Find provider config
				var provCfg *config.ProviderConfig
				for i := range cfg.Providers {
					if cfg.Providers[i].ID == e.ProviderID {
						provCfg = &cfg.Providers[i]
						break
					}
				}
				if provCfg == nil {
					continue
				}
				result := prober.Probe(ctx, e, *provCfg)
				entry := cat.Find(e.ProviderID, e.ModelID)
				if entry == nil {
					continue
				}
				if result.IsAccessible {
					entry.NeedsReverification = false
					entry.LastVerifiedAt = time.Now()
					log.Printf("probe: %s/%s ✓ still free", e.ProviderID, e.ModelID)
				} else if result.StatusCode == 402 || result.StatusCode == 403 {
					entry.IsFree = false
					log.Printf("probe: %s/%s ✗ no longer free (status %d)", e.ProviderID, e.ModelID, result.StatusCode)
				} else {
					log.Printf("probe: %s/%s ? status %d (keeping as free)", e.ProviderID, e.ModelID, result.StatusCode)
				}
				updated++
			}

			if err := catalog.Save(cat, cfg.Catalog.Path); err != nil {
				return fmt.Errorf("saving catalog: %w", err)
			}
			log.Printf("probe: updated %d entries", updated)
			return nil
		},
	}
}

// refreshLLMCmd uses an LLM to diff the catalog against live provider info.
func refreshLLMCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "refresh-llm",
		Short: "Use LLM to check for free tier changes and update catalog diff",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			cat, err := loadCatalogForRead(cfg)
			if err != nil {
				return fmt.Errorf("loading catalog: %w", err)
			}

			promptFile := cfg.Refresh.PromptFile
			if promptFile == "" {
				promptFile = config.FindDataFile("refresh-prompt.txt", cfgFile)
			}

			refresher := &scan.LLMRefresher{
				Client:     &http.Client{Timeout: 60 * time.Second},
				PromptFile: promptFile,
				Cfg:        &cfg.Refresh,
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()

			diff, err := refresher.Refresh(ctx, cat, cfg.Providers)
			if err != nil {
				return fmt.Errorf("LLM refresh: %w", err)
			}

			log.Printf("refresh: changed=%d, added=%d, removed_confidence=%d",
				len(diff.Changed), len(diff.Added), len(diff.RemovedConfidence))

			scan.MergeDiff(cat, diff)

			if err := catalog.Save(cat, cfg.Catalog.Path); err != nil {
				return fmt.Errorf("saving catalog: %w", err)
			}
			log.Printf("refresh: catalog updated at %s", cfg.Catalog.Path)
			return nil
		},
	}
}

// exportMDCmd renders the catalog as a Markdown page of free models.
func exportMDCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "export-md",
		Short: "Render the catalog as a Markdown list of free models",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			cat, err := loadCatalogForRead(cfg)
			if err != nil {
				return fmt.Errorf("loading catalog: %w", err)
			}
			w := os.Stdout
			if out != "" {
				f, err := os.Create(out)
				if err != nil {
					return err
				}
				defer f.Close()
				w = f
			}
			return cat.WriteMarkdown(w)
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "write to file instead of stdout")
	return cmd
}
