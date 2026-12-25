package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/otelcol"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/setup"
)

// renderedURI is the default config location of `ember run`: the provider below renders it from EMBER_HOME.
const renderedURI = "ember:config"

// internalMetricsKey is the collector's standard setting for its own metrics.
const internalMetricsKey = "service::telemetry::metrics"

type runFlags struct {
	mode, collectorConfig string
	rescan                time.Duration
	// own is a collector config named by --collector-config or --config, instead of the one rendered from config.yaml.
	own bool
}

// newRunCommand is the upstream collector command (`validate`, `components`, `--config`) under `ember run`, with the
// config rendered from EMBER_HOME/config.yaml unless --collector-config or --config names one.
func newRunCommand(collector otelcol.CollectorSettings, sys System) *cobra.Command {
	f := &runFlags{}
	resolver := &collector.ConfigProviderSettings.ResolverSettings
	resolver.ProviderFactories = append(slices.Clone(resolver.ProviderFactories),
		confmap.NewProviderFactory(func(confmap.ProviderSettings) confmap.Provider { return renderedProvider{sys: sys, flags: f} }))
	resolver.URIs = []string{renderedURI}
	resolver.ConverterFactories = append(slices.Clone(resolver.ConverterFactories),
		confmap.NewConverterFactory(func(confmap.ConverterSettings) confmap.Converter { return internalMetricsOff{} }))
	cmd := otelcol.NewCommand(collector)
	cmd.Use = "run"
	cmd.Short = "Run the collector in the foreground"
	flags := cmd.PersistentFlags()
	flags.StringVar(&f.mode, "mode", "", "agent or gateway; overrides mode in config.yaml")
	flags.StringVar(&f.collectorConfig, "collector-config", "", "run this collector config file instead of the one rendered from config.yaml")
	flags.DurationVar(&f.rescan, "rescan", 0, "re-emit sessions active within this duration")
	cmd.PersistentPreRunE = func(c *cobra.Command, _ []string) error {
		configFlag := c.Flags().Lookup("config")
		if f.collectorConfig != "" {
			if configFlag == nil {
				return errors.New("--collector-config: this command takes no collector config")
			}
			if configFlag.Changed {
				return errors.New("--collector-config and --config both name a collector config; pass one")
			}
		}
		own := f.collectorConfig != "" || configFlag != nil && configFlag.Changed
		f.own = own
		switch {
		case own && (f.mode != "" || f.rescan != 0):
			return errors.New("--mode and --rescan apply only to the config rendered from config.yaml, not to --collector-config or --config")
		case f.mode != "" && f.mode != config.ModeAgent && f.mode != config.ModeGateway:
			return fmt.Errorf("--mode: %q is not one of agent, gateway", f.mode)
		}
		if err := checkRescan(f.rescan); err != nil {
			return err
		}
		if f.collectorConfig != "" {
			if err := c.Flags().Set("config", "file:"+f.collectorConfig); err != nil {
				return fmt.Errorf("--collector-config: %w", err)
			}
		}
		if _, _, err := sys.homes(); own && err != nil {
			return nil // a collector config of its own may run without a home directory, and so without export.env
		}
		return loadExportEnv(sys)
	}
	runCollector := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		if f.own {
			return runCollector(c, args)
		}
		stop, err := startStack(c.Context(), c.ErrOrStderr(), sys, f.mode)
		if err != nil {
			return err
		}
		defer stop() // after the collector has flushed to the stack
		return runCollector(c, args)
	}
	return cmd
}

func checkRescan(d time.Duration) error {
	if d < 0 {
		return errors.New("--rescan: must not be negative, e.g. 24h")
	}
	return nil
}

// loadExportEnv adds EMBER_HOME/export.env's variables that the environment does not set, so the collector expands
// the config's `${env:…}` references (export headers, the hash key) from it.
func loadExportEnv(sys System) error {
	_, emberHome, err := sys.homes()
	if err != nil {
		return err
	}
	path := filepath.Join(emberHome, "export.env")
	data, err := sys.Files.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	vars := setup.ParseEnv(data)
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		if _, set := sys.LookupEnv(name); set {
			continue
		}
		if err := sys.Setenv(name, vars[name]); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

// renderedProvider resolves renderedURI to the collector config rendered from EMBER_HOME/config.yaml.
type renderedProvider struct {
	sys   System
	flags *runFlags
}

func (p renderedProvider) Retrieve(context.Context, string, confmap.WatcherFunc) (*confmap.Retrieved, error) {
	rendered, err := renderCollectorConfig(p.sys, *p.flags)
	if err != nil {
		return nil, err
	}
	return confmap.NewRetrieved(rendered)
}

func (renderedProvider) Scheme() string { return "ember" }

func (renderedProvider) Shutdown(context.Context) error { return nil }

func renderCollectorConfig(sys System, f runFlags) (map[string]any, error) {
	_, emberHome, err := sys.homes()
	if err != nil {
		return nil, err
	}
	cfg, err := loadConfig(sys, f.mode)
	if err != nil {
		return nil, err
	}
	return config.Render(cfg, config.RenderOptions{EmberHome: emberHome, Rescan: f.rescan, Lookup: sys.LookupEnv}), nil
}

// loadConfig reads and validates EMBER_HOME/config.yaml; a non-empty mode overrides its mode.
func loadConfig(sys System, mode string) (config.Config, error) {
	_, emberHome, err := sys.homes()
	if err != nil {
		return config.Config{}, err
	}
	path := filepath.Join(emberHome, "config.yaml")
	data, err := sys.Files.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return config.Config{}, fmt.Errorf("%s does not exist; run ember setup, or pass --collector-config FILE", path)
	}
	if err != nil {
		return config.Config{}, fmt.Errorf("read %s: %w", path, err)
	}
	cfg, err := config.Decode(bytes.NewReader(data))
	if err != nil {
		return config.Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if mode != "" {
		cfg.Mode = mode
	}
	if err := config.Validate(cfg, sys.LookupEnv); err != nil {
		return config.Config{}, fmt.Errorf("%s is not valid:\n%w", path, err)
	}
	return cfg, nil
}

// internalMetricsOff turns the collector's own metrics off when the config does not set service.telemetry.metrics
// (an empty section counts as not set). A service or telemetry value that is not a section is left for the
// collector to reject.
// Upstream they default to a Prometheus endpoint on localhost:8888, so a second collector on the machine, or
// anything else on that port, would stop Ember from starting.
type internalMetricsOff struct{}

func (internalMetricsOff) Convert(_ context.Context, conf *confmap.Conf) error {
	for _, parent := range []string{"service", "service::telemetry"} {
		if !sectionOrNil(conf.Get(parent)) {
			return nil
		}
	}
	if metrics := conf.Get(internalMetricsKey); metrics != nil {
		if section, ok := metrics.(map[string]any); !ok || len(section) > 0 {
			return nil
		}
	}
	err := conf.Merge(confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{"telemetry": map[string]any{"metrics": map[string]any{"level": "none"}}},
	}))
	if err != nil {
		return fmt.Errorf("turn internal metrics off: %w", err)
	}
	return nil
}

func sectionOrNil(value any) bool {
	_, ok := value.(map[string]any)
	return ok || value == nil
}
