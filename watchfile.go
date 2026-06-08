// Package watchfiles provides an fsnotify-backed file watcher for uconfig.
// Add it as a plugin to enable automatic config reloading on file changes:
//
//	conf := uconfig.Classic[Config](files, watchfiles.New())
//	conf.Watch(ctx, func(ctx context.Context, c *Config) error { ... })
package watchfiles

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/omeid/uconfig/plugins"
)

// New returns a plugin that watches all file-backed plugins for changes.
// It implements Extension (to discover file paths from sibling plugins)
// and Updater (to signal changes to Watch).
func New() plugins.Plugin {
	return &watcher{}
}

type watcher struct {
	w           *fsnotify.Watcher
	watchSet    map[string]bool
}

// Extend discovers resolved file paths from sibling file plugins and
// sets up fsnotify watches. Runs during Parse, after file walkers have
// resolved their paths.
func (e *watcher) Extend(ps []plugins.Plugin) error {
	var paths []string
	for _, p := range ps {
		if sp, ok := p.(plugins.SourcePaths); ok {
			for _, src := range sp.SourcePaths() {
				paths = append(paths, src.Path)
			}
		}
	}

	if len(paths) == 0 {
		return nil
	}

	if e.w == nil {
		w, err := fsnotify.NewWatcher()
		if err != nil {
			return err
		}
		e.w = w
	}

	if e.watchSet == nil {
		e.watchSet = make(map[string]bool, len(paths))
	}

	for _, path := range paths {
		abs, _ := filepath.Abs(path)
		e.watchSet[abs] = true
		if !slices.Contains(e.w.WatchList(), path) {
			if err := e.w.Add(abs); err != nil {
				// File may not exist yet; watch the parent directory.
				e.w.Add(filepath.Dir(abs)) //nolint:errcheck // best-effort fallback
			}
		}
	}

	return nil
}

// Parse is a no-op; the watcher does not provide config values.
func (e *watcher) Parse() error { return nil }

// Updated implements plugins.Updater. It blocks until any watched
// file changes or the context is cancelled.
func (e *watcher) Updated(ctx context.Context) bool {
	if e.w == nil {
		<-ctx.Done()
		return false
	}

	var debounce <-chan time.Time
	for {
		select {
		case event, ok := <-e.w.Events:
			if !ok {
				return false
			}
			abs, _ := filepath.Abs(event.Name)
			dir := filepath.Dir(abs)
			if !e.watchSet[abs] && !e.watchSet[dir] {
				continue
			}
			if event.Has(fsnotify.Write) || event.Has(fsnotify.Create) {
				// Re-add: editors do atomic saves (write tmp + rename)
				// which changes the inode.
				e.w.Add(abs) //nolint:errcheck // best-effort re-watch
				debounce = time.After(200 * time.Millisecond)
			}
			if event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
				e.w.Add(filepath.Dir(abs)) //nolint:errcheck // best-effort fallback
			}

		case <-debounce:
			return true

		case <-e.w.Errors:
			continue

		case <-ctx.Done():
			_ = e.w.Close()
			return false
		}
	}
}
