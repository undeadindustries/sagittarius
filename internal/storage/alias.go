package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// ChatsDirName is the per-project subdirectory of tmp/<slug> that holds
// session JSONL files. session.ChatsDir builds on it. It lives here because
// the alias merge below must find the chats of every slug.
const ChatsDirName = "chats"

// registryVersionAliasesMerged marks a projects.json whose split slugs have
// been merged (AD-210 follow-up). Bump it for future one-time migrations.
const registryVersionAliasesMerged = 1

// chatsDirPerm matches the recorder's chats directory permissions.
const chatsDirPerm = 0o700

// mergeAliasSlugs repairs registries split by the pre-AD-210 behavior.
// Chats were keyed on the cleaned path spelling and snapshots on the
// symlink-resolved one, so one directory could own two slugs. ProjectSlug
// now returns a single slug, so chats left under the other slug vanished
// from resume and the session lists.
//
// For each directory with more than one slug it picks a primary (the slug
// already stored under the canonical spelling, otherwise the
// lexicographically smallest) and records it under the canonical key. It
// then hard-links every chat file of the other slugs into the primary's
// chats directory. Hard links are non-destructive: the alias files stay where
// older binaries expect them, and both paths name one inode, so appends from
// either side stay in sync. Alias registry keys are left untouched for the
// same reason.
//
// The merge is best-effort and idempotent. Failures are logged rather than
// returned so a damaged alias directory cannot block every session start.
func (r *projectRegistry) mergeAliasSlugs(data *registryData) {
	groups := make(map[string][]string)
	for root := range data.Projects {
		canonical, err := r.normalizePath(root)
		if err != nil {
			continue
		}
		groups[canonical] = append(groups[canonical], root)
	}
	for canonical, roots := range groups {
		slugs := distinctSlugs(data.Projects, roots)
		if len(slugs) < 2 {
			continue
		}
		primary, ok := data.Projects[canonical]
		if !ok && runtime.GOOS == "windows" {
			for _, root := range roots {
				if strings.EqualFold(root, canonical) {
					primary, ok = data.Projects[root], true
					break
				}
			}
		}
		if !ok {
			primary = slugs[0]
			data.Projects[canonical] = primary
		}
		for _, alias := range slugs {
			if alias == primary {
				continue
			}
			if err := r.linkAliasChats(alias, primary); err != nil {
				slog.Warn("storage: could not merge chats from alias slug",
					"project", canonical, "alias", alias, "primary", primary, "err", err)
			}
			if err := r.linkAliasPlans(alias, primary); err != nil {
				slog.Warn("storage: could not merge plans from alias slug",
					"project", canonical, "alias", alias, "primary", primary, "err", err)
			}
		}
	}
}

// distinctSlugs returns the sorted unique slugs registered for roots.
func distinctSlugs(projects map[string]string, roots []string) []string {
	seen := make(map[string]struct{}, len(roots))
	out := make([]string, 0, len(roots))
	for _, root := range roots {
		slug := projects[root]
		if _, dup := seen[slug]; dup || slug == "" {
			continue
		}
		seen[slug] = struct{}{}
		out = append(out, slug)
	}
	sort.Strings(out)
	return out
}

// linkAliasChats hard-links each regular file in tmp/<alias>/chats into
// tmp/<primary>/chats. A name already present in the primary is skipped. If
// it is a different file, that is reported so nothing is silently shadowed.
func (r *projectRegistry) linkAliasChats(alias, primary string) error {
	src := filepath.Join(r.tmpDir, alias, ChatsDirName)
	dst := filepath.Join(r.tmpDir, primary, ChatsDirName)

	entries, err := os.ReadDir(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s: %w", src, err)
	}
	if err := os.MkdirAll(dst, chatsDirPerm); err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}

	var errs []error
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		from := filepath.Join(src, e.Name())
		to := filepath.Join(dst, e.Name())
		if err := os.Link(from, to); err != nil {
			if errors.Is(err, fs.ErrExist) && sameFile(from, to) {
				continue
			}
			errs = append(errs, fmt.Errorf("link %s: %w", e.Name(), err))
		}
	}
	return errors.Join(errs...)
}

// linkAliasPlans hard-links non-dotfile regular files in plans/<alias> into
// plans/<primary> so alias merges preserve plans alongside chats without
// clobbering .project_root ownership markers.
func (r *projectRegistry) linkAliasPlans(alias, primary string) error {
	if r.plansDir == "" {
		return nil
	}
	src := filepath.Join(r.plansDir, alias)
	dst := filepath.Join(r.plansDir, primary)

	entries, err := os.ReadDir(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s: %w", src, err)
	}
	var regular []string
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		regular = append(regular, e.Name())
	}
	if len(regular) == 0 {
		return nil
	}
	if err := os.MkdirAll(dst, chatsDirPerm); err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}

	var errs []error
	for _, name := range regular {
		from := filepath.Join(src, name)
		to := filepath.Join(dst, name)
		if err := os.Link(from, to); err != nil {
			if errors.Is(err, fs.ErrExist) && sameFile(from, to) {
				continue
			}
			errs = append(errs, fmt.Errorf("link %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// sameFile reports whether two paths name the same inode.
func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}
