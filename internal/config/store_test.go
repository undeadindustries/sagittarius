package config_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestStoreRegistryPreventsConcurrentLostUpdatesAndSyncsSiblings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}

	var events atomic.Int64
	unsub := reg.Subscribe(func(config.ChangeEvent) {
		events.Add(1)
	})
	defer unsub()

	repoA := t.TempDir()
	repoB := t.TempDir()

	docsA, relA, err := reg.OpenDocuments(repoA)
	if err != nil {
		t.Fatalf("OpenDocuments(repoA): %v", err)
	}
	defer relA()

	docsB, relB, err := reg.OpenDocuments(repoB)
	if err != nil {
		t.Fatalf("OpenDocuments(repoB): %v", err)
	}
	defer relB()

	startVer := docsA.GlobalVersion()
	if startVer != 1 {
		t.Fatalf("initial GlobalVersion = %d, want 1", startVer)
	}

	var g errgroup.Group
	g.Go(func() error {
		return docsA.MutateGlobal(func(s *config.Settings) error {
			return s.SetUITheme("greyscale")
		})
	})
	g.Go(func() error {
		return docsB.MutateGlobal(func(s *config.Settings) error {
			rounds := 42
			if s.Sagittarius == nil {
				s.Sagittarius = &config.SagittariusSettings{}
			}
			s.Sagittarius.MaxToolRounds = &rounds
			return nil
		})
	})
	if err := g.Wait(); err != nil {
		t.Fatalf("concurrent MutateGlobal failed: %v", err)
	}

	// Both updates must survive in both sessions AND on disk (reloaded fresh).
	for name, d := range map[string]*config.Documents{"docsA": docsA, "docsB": docsB} {
		merged := d.Merged()
		if got := merged.UI().Theme; got != "greyscale" {
			t.Fatalf("%s lost ui.theme update: got %q, want greyscale", name, got)
		}
		if got := config.ResolveMaxToolRounds(merged.Sagittarius, 100); got != 42 {
			t.Fatalf("%s lost maxToolRounds update: got %d, want 42", name, got)
		}
	}

	reloaded, err := config.LoadDocuments(repoA)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	if got := reloaded.Merged().UI().Theme; got != "greyscale" {
		t.Fatalf("disk lost ui.theme: %q", got)
	}
	if got := config.ResolveMaxToolRounds(reloaded.Merged().Sagittarius, 100); got != 42 {
		t.Fatalf("disk lost maxToolRounds: %d", got)
	}

	if events.Load() != 2 {
		t.Fatalf("ChangeEvent count = %d, want 2", events.Load())
	}

	// Stale ifVersion must fail closed with ErrSettingsConflict.
	err = docsA.MutateGlobalIfVersion(startVer, func(s *config.Settings) error {
		return s.SetUITheme("default")
	})
	if !errors.Is(err, config.ErrSettingsConflict) {
		t.Fatalf("MutateGlobalIfVersion(stale) = %v, want ErrSettingsConflict", err)
	}
}

func TestProjectStoreConcurrentWritesAndOptimisticLocking(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}

	repo := t.TempDir()
	docs1, rel1, err := reg.OpenDocuments(repo)
	if err != nil {
		t.Fatalf("OpenDocuments 1: %v", err)
	}
	defer rel1()

	docs2, rel2, err := reg.OpenDocuments(repo)
	if err != nil {
		t.Fatalf("OpenDocuments 2: %v", err)
	}
	defer rel2()

	initialProjVer := docs1.ProjectVersion()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = docs1.MutateProject(func(project, _ *config.Settings) error {
			if project.Sagittarius == nil {
				project.Sagittarius = &config.SagittariusSettings{}
			}
			project.Sagittarius.DefaultMode = "plan"
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		_ = docs2.MutateProject(func(project, _ *config.Settings) error {
			on := true
			if project.Sagittarius == nil {
				project.Sagittarius = &config.SagittariusSettings{}
			}
			project.Sagittarius.ScriptToolEnabled = &on
			return nil
		})
	}()
	wg.Wait()

	if docs1.Merged().Sagittarius.DefaultMode != "plan" || !config.ScriptToolEnabled(docs1.Merged(), nil) {
		t.Fatalf("docs1 project merge lost concurrent write: %+v", docs1.Merged().Sagittarius)
	}
	if docs2.Merged().Sagittarius.DefaultMode != "plan" || !config.ScriptToolEnabled(docs2.Merged(), nil) {
		t.Fatalf("docs2 project merge lost concurrent write: %+v", docs2.Merged().Sagittarius)
	}

	err = docs1.MutateProjectIfVersion(initialProjVer, func(project, _ *config.Settings) error {
		project.Sagittarius.DefaultMode = "ask"
		return nil
	})
	if !errors.Is(err, config.ErrSettingsConflict) {
		t.Fatalf("MutateProjectIfVersion(stale) = %v, want ErrSettingsConflict", err)
	}
}
