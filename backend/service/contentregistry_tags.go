package service

import (
	"context"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/registry"
)

// The most tags kept for one package and the longest tag kept. A Bait Box holds
// its tags to the same sizes, so a longer value is not a real tag.
const (
	maxPackageTags   = 20
	maxPackageTagLen = 32
	// the longest namespace or package name tags are kept for
	maxPackageIDPartLen = 128
	// the most tag rows kept for one Bait Box
	maxPackageTagRows = 20000
)

// PackageTagView is one tag an installed entity carries from its package.
type PackageTagView struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

// cleanTagText reports whether s can be stored as a tag or a color: not empty,
// at most max bytes, valid UTF-8 and without control characters. Postgres
// refuses a NUL in text, so one such tag would fail the whole write.
func cleanTagText(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	return !strings.ContainsFunc(s, unicode.IsControl)
}

// packageTagRows turns the tags of a Bait Box package list into rows to store.
// Each package keeps its first maxPackageTags tags, once each, lowercased as
// a Bait Box keeps them. A tag that is empty after trimming, too long or not
// plain text is left out, and a color that is no tag color is dropped. The
// installed packages go first and the rows stop at maxPackageTagRows, so a
// Bait Box with a huge list cannot fill the table and the tags that are shown
// are the last to be cut.
func packageTagRows(index *registry.IndexResult, installed map[string]bool) []*database.RegistryPackageTag {
	rows := []*database.RegistryPackageTag{}
	seenPackage := map[string]bool{}
	add := func(p registry.PackageSummary) {
		id := p.Namespace + "/" + p.Name
		if seenPackage[id] || len(rows) >= maxPackageTagRows {
			return
		}
		seenPackage[id] = true
		if !cleanTagText(p.Namespace, maxPackageIDPartLen) || !cleanTagText(p.Name, maxPackageIDPartLen) ||
			strings.Contains(p.Namespace, "/") || strings.Contains(p.Name, "/") {
			return
		}
		seen := map[string]bool{}
		for _, t := range p.Tags {
			tag := strings.ToLower(strings.TrimSpace(t))
			if !cleanTagText(tag, maxPackageTagLen) || seen[tag] {
				continue
			}
			if len(seen) >= maxPackageTags || len(rows) >= maxPackageTagRows {
				break
			}
			seen[tag] = true
			color := index.TagColors[t]
			if !IsTagColor(color) {
				color = ""
			}
			rows = append(rows, &database.RegistryPackageTag{PackageID: id, Tag: tag, Color: color})
		}
	}
	for _, p := range index.Packages {
		if installed[p.Namespace+"/"+p.Name] {
			add(p)
		}
	}
	for _, p := range index.Packages {
		add(p)
	}
	return rows
}

// packageTagKeys lists the rows as sorted text keys, to compare two sets.
func packageTagKeys(rows []*database.RegistryPackageTag) []string {
	keys := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, r.PackageID+"\x1f"+r.Tag+"\x1f"+r.Color)
	}
	sort.Strings(keys)
	return keys
}

// syncPackageTags stores the tags of a Bait Box package list, so installed
// entities can show and be filtered by the tags of their package. It writes
// only when the tags changed. A failure is logged and not returned: the tags
// are a convenience and must not fail the request that read the list.
func (s *ContentRegistry) syncPackageTags(ctx context.Context, registryID *uuid.UUID, index *registry.IndexResult) {
	if index == nil || registryID == nil {
		return
	}
	s.tagSyncMu.Lock()
	defer s.tagSyncMu.Unlock()
	stored, err := s.RegistryRepository.GetRegistryPackageTags(ctx, registryID)
	if err != nil {
		s.Logger.Warnw("failed to read the stored package tags", "error", err)
		return
	}
	packages, err := s.RegistryRepository.GetAllInstalledPackages(ctx)
	if err != nil {
		s.Logger.Warnw("failed to read the installed packages", "error", err)
		return
	}
	installed := map[string]bool{}
	for _, ip := range packages {
		if ip.RegistryID != nil && *ip.RegistryID == *registryID {
			installed[ip.PackageID] = true
		}
	}
	rows := packageTagRows(index, installed)
	have, want := packageTagKeys(stored), packageTagKeys(rows)
	if len(have) == len(want) {
		same := true
		for i := range have {
			if have[i] != want[i] {
				same = false
				break
			}
		}
		if same {
			return
		}
	}
	if err := s.RegistryRepository.ReplaceRegistryPackageTags(ctx, registryID, rows); err != nil {
		s.Logger.Warnw("failed to store the package tags", "error", err)
	}
}

// installedPackageTags returns the stored tags of the installed packages by
// registry id and package id.
func (s *ContentRegistry) installedPackageTags(ctx context.Context) (map[string][]PackageTagView, error) {
	rows, err := s.RegistryRepository.GetInstalledPackageTags(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]PackageTagView{}
	for _, r := range rows {
		if r.RegistryID == nil {
			continue
		}
		key := r.RegistryID.String() + "/" + r.PackageID
		out[key] = append(out[key], PackageTagView{Name: r.Tag, Color: r.Color})
	}
	return out, nil
}
