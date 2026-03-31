package watchfiles_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/omeid/uconfig"
	watchfiles "github.com/omeid/uconfig-watchfiles"
	"github.com/omeid/uconfig/plugins"
	"github.com/omeid/uconfig/plugins/file"
)

type testConfig struct {
	Name  string `json:"name" default:"default"`
	Value int    `json:"value" default:"0"`
}

func TestMain(m *testing.M) {
	flag.Parse()
	// Strip test flags so uconfig's flag plugin doesn't choke on them.
	os.Args = os.Args[:1]
	os.Exit(m.Run())
}

func writeJSON(t testing.TB, path string, v any) {
	t.Helper()
	data, _ := json.Marshal(v)
	os.MkdirAll(filepath.Dir(path), 0755)
	os.WriteFile(path, data, 0644)
}

func newConf(path string) uconfig.Config[testConfig] {
	files := uconfig.Files{{Path: file.Absolute(path), Unmarshal: json.Unmarshal, Optional: true}}
	return uconfig.Classic[testConfig](files, watchfiles.New())
}

// --- Unit tests for the watcher extension ---

func TestNewImplementsExtension(t *testing.T) {
	plug := watchfiles.New()
	if _, ok := plug.(plugins.Extension); !ok {
		t.Fatal("watchfiles.New() should implement plugins.Extension")
	}
}

func TestNewImplementsUpdater(t *testing.T) {
	plug := watchfiles.New()
	if _, ok := plug.(plugins.Updater); !ok {
		t.Fatal("watchfiles.New() should implement plugins.Updater")
	}
}

func TestParseIsNoop(t *testing.T) {
	plug := watchfiles.New()
	if err := plug.Parse(); err != nil {
		t.Fatalf("Parse should be a no-op, got: %v", err)
	}
}

func TestExtendNoFiles(t *testing.T) {
	plug := watchfiles.New()
	ext := plug.(plugins.Extension)

	// No file plugins in the list.
	err := ext.Extend([]plugins.Plugin{plug})
	if err != nil {
		t.Fatalf("Extend with no files should succeed, got: %v", err)
	}
}

func TestExtendFindsFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{})

	filePlug := file.New(path, json.Unmarshal, file.Config{Optional: true})
	filePlug.(plugins.Walker).Walk(&struct{}{})

	wPlug := watchfiles.New()
	ext := wPlug.(plugins.Extension)

	err := ext.Extend([]plugins.Plugin{filePlug, wPlug})
	if err != nil {
		t.Fatalf("Extend should succeed, got: %v", err)
	}
}

func TestUpdatedReturnsFalseOnCancelWithNoFiles(t *testing.T) {
	plug := watchfiles.New()
	ext := plug.(plugins.Extension)
	ext.Extend([]plugins.Plugin{plug}) // no file plugins

	updater := plug.(plugins.Updater)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	if updater.Updated(ctx) {
		t.Fatal("Updated should return false when cancelled with no files")
	}
}

func TestUpdatedReturnsFalseOnCancel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{})

	filePlug := file.New(path, json.Unmarshal, file.Config{Optional: true})
	filePlug.(plugins.Walker).Walk(&struct{}{})

	wPlug := watchfiles.New()
	wPlug.(plugins.Extension).Extend([]plugins.Plugin{filePlug, wPlug})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)

	go func() {
		done <- wPlug.(plugins.Updater).Updated(ctx)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case got := <-done:
		if got {
			t.Fatal("Updated should return false on context cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Updated didn't return after cancel")
	}
}

func TestUpdatedReturnsTrueOnFileChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"v": 1})

	filePlug := file.New(path, json.Unmarshal, file.Config{Optional: true})
	filePlug.(plugins.Walker).Walk(&struct{}{})

	wPlug := watchfiles.New()
	wPlug.(plugins.Extension).Extend([]plugins.Plugin{filePlug, wPlug})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan bool, 1)
	go func() {
		done <- wPlug.(plugins.Updater).Updated(ctx)
	}()

	time.Sleep(100 * time.Millisecond)
	writeJSON(t, path, map[string]any{"v": 2})

	select {
	case got := <-done:
		if !got {
			t.Fatal("Updated should return true on file change")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Updated didn't return after file change")
	}
}

// --- Integration tests ---

func TestWatchInitialParse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"name": "initial", "value": 42})

	conf := newConf(path)

	var got *testConfig
	err := conf.Watch(context.Background(), func(ctx context.Context, c *testConfig) error {
		got = c
		return nil
	})

	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("callback was never called")
	}
	if got.Name != "initial" {
		t.Fatalf("expected %q, got %q", "initial", got.Name)
	}
	if got.Value != 42 {
		t.Fatalf("expected 42, got %d", got.Value)
	}
}

func TestWatchReloadsOnFileChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"name": "v1", "value": 1})

	conf := newConf(path)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := make(chan *testConfig, 10)
	go conf.Watch(ctx, func(ctx context.Context, c *testConfig) error {
		calls <- c
		<-ctx.Done()
		return nil
	})

	initial := <-calls
	if initial.Name != "v1" {
		t.Fatalf("expected v1, got %s", initial.Name)
	}

	time.Sleep(100 * time.Millisecond)
	writeJSON(t, path, map[string]any{"name": "v2", "value": 2})

	select {
	case reloaded := <-calls:
		if reloaded.Name != "v2" {
			t.Fatalf("expected v2, got %s", reloaded.Name)
		}
		if reloaded.Value != 2 {
			t.Fatalf("expected 2, got %d", reloaded.Value)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for reload")
	}
}

func TestWatchCallbackErrorAborts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"name": "fail"})

	conf := newConf(path)
	sentinel := os.ErrPermission

	err := conf.Watch(context.Background(), func(ctx context.Context, c *testConfig) error {
		return sentinel
	})

	if err != sentinel {
		t.Fatalf("expected sentinel error, got %v", err)
	}
}

func TestWatchContextCancel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"name": "cancel"})

	conf := newConf(path)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- conf.Watch(ctx, func(ctx context.Context, c *testConfig) error {
			<-ctx.Done()
			return nil
		})
	}()

	time.Sleep(200 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil && err != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Watch didn't stop after cancel")
	}
}

func TestWatchMultipleReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"name": "r0", "value": 0})

	conf := newConf(path)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := make(chan *testConfig, 10)
	go conf.Watch(ctx, func(ctx context.Context, c *testConfig) error {
		calls <- c
		<-ctx.Done()
		return nil
	})

	<-calls // initial

	for i := 1; i <= 3; i++ {
		time.Sleep(500 * time.Millisecond)
		writeJSON(t, path, map[string]any{"value": i})

		select {
		case c := <-calls:
			if c.Value != i {
				t.Fatalf("reload %d: expected %d, got %d", i, i, c.Value)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timeout waiting for reload %d", i)
		}
	}
}

func TestWatchDefaultsApplied(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{})

	conf := newConf(path)

	var got *testConfig
	conf.Watch(context.Background(), func(ctx context.Context, c *testConfig) error {
		got = c
		return nil
	})

	if got.Name != "default" {
		t.Fatalf("expected default from tag, got %q", got.Name)
	}
	if got.Value != 0 {
		t.Fatalf("expected 0 from default tag, got %d", got.Value)
	}
}

func TestWatchFileOverridesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"name": "from-file", "value": 99})

	conf := newConf(path)

	var got *testConfig
	conf.Watch(context.Background(), func(ctx context.Context, c *testConfig) error {
		got = c
		return nil
	})

	if got.Name != "from-file" {
		t.Fatalf("expected from-file, got %q", got.Name)
	}
	if got.Value != 99 {
		t.Fatalf("expected 99, got %d", got.Value)
	}
}

func TestWatchEnvOverridesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"name": "from-file"})

	t.Setenv("NAME", "from-env")

	conf := newConf(path)

	var got *testConfig
	conf.Watch(context.Background(), func(ctx context.Context, c *testConfig) error {
		got = c
		return nil
	})

	if got.Name != "from-env" {
		t.Fatalf("expected from-env, got %q", got.Name)
	}
}

func TestWatchReloadPreservesEnvAndFlags(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"value": 1})

	t.Setenv("NAME", "from-env")

	conf := newConf(path)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := make(chan *testConfig, 10)
	go conf.Watch(ctx, func(ctx context.Context, c *testConfig) error {
		calls <- c
		<-ctx.Done()
		return nil
	})

	initial := <-calls
	if initial.Name != "from-env" {
		t.Fatalf("expected from-env, got %s", initial.Name)
	}
	if initial.Value != 1 {
		t.Fatalf("expected 1, got %d", initial.Value)
	}

	// Change file -- env should still apply.
	time.Sleep(100 * time.Millisecond)
	writeJSON(t, path, map[string]any{"value": 2})

	select {
	case reloaded := <-calls:
		if reloaded.Name != "from-env" {
			t.Fatalf("env should persist across reloads, got %s", reloaded.Name)
		}
		if reloaded.Value != 2 {
			t.Fatalf("expected 2 from file, got %d", reloaded.Value)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for reload")
	}
}

func TestWatchOptionalMissingFile(t *testing.T) {
	conf := newConf("/nonexistent/config.json")

	var got *testConfig
	err := conf.Watch(context.Background(), func(ctx context.Context, c *testConfig) error {
		got = c
		return nil
	})

	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "default" {
		t.Fatalf("expected default, got %q", got.Name)
	}
}

func TestWatchNoFiles(t *testing.T) {
	// Config with no file plugin -- Watch should call fn once.
	conf := uconfig.New[testConfig]()

	var called bool
	err := conf.Watch(context.Background(), func(ctx context.Context, c *testConfig) error {
		called = true
		return nil
	})

	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("callback should be called even with no files")
	}
}

func TestWatchBadConfigKeepsOld(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{"name": "good", "value": 1})

	conf := newConf(path)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := make(chan *testConfig, 10)
	go conf.Watch(ctx, func(ctx context.Context, c *testConfig) error {
		calls <- c
		<-ctx.Done()
		return nil
	})

	<-calls // initial

	time.Sleep(100 * time.Millisecond)
	os.WriteFile(path, []byte("{invalid"), 0644)

	time.Sleep(500 * time.Millisecond)
	writeJSON(t, path, map[string]any{"name": "recovered", "value": 2})

	select {
	case c := <-calls:
		if c.Name != "recovered" {
			t.Fatalf("expected recovered, got %s", c.Name)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for recovery")
	}
}

func TestWatchUsageRequest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeJSON(t, path, map[string]any{})

	origArgs := os.Args
	os.Args = []string{"test", "-help"}
	defer func() { os.Args = origArgs }()

	conf := newConf(path)
	err := conf.Watch(context.Background(), func(ctx context.Context, c *testConfig) error {
		t.Fatal("callback should not be called on usage request")
		return nil
	})

	if !errors.Is(err, uconfig.ErrUsage) {
		t.Fatalf("expected ErrUsage, got %v", err)
	}
}
