package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
)

// maxInstallAllPackages caps how many packages one install all plan covers, so
// a huge Bait Box cannot make one request look up an unbounded number of
// packages. A larger Bait Box is installed one namespace at a time.
const maxInstallAllPackages = 500

// maxInstallAllLookups caps the manifest lookups of one plan, the packages in
// scope plus the packages they reference outside it.
const maxInstallAllLookups = 2000

// The reasons a package in an install all plan cannot be installed in bulk.
const (
	// the Bait Box did not answer for the package or one it references.
	installAllUnreadable = "unreadable"
	// the token may not read the package or one it references.
	installAllRefused = "refused"
	// the package references a package that is gone from the Bait Box.
	installAllBroken = "broken"
	// the install overwrites a global report template, which needs a confirm.
	installAllReportTemplate = "reportTemplate"
	// the install brings a remote browser or script package and the Bait Box
	// is not set to allow packages that run code.
	installAllCode = "code"
)

// InstallAllVariable is one variable an install in the plan reads. PackageID is
// the package that declares it, and Key is the map key the install reads its
// value under.
type InstallAllVariable struct {
	registry.Variable
	Scope     string `json:"scope,omitempty"`
	Key       string `json:"key"`
	PackageID string `json:"packageId"`
}

// InstallAllPackage is one package of an install all plan. Installs lists the
// other packages its install brings along when none of them is installed yet,
// and Variables are the variables of the package and of those packages.
type InstallAllPackage struct {
	ID        string               `json:"id"`
	Namespace string               `json:"namespace"`
	Name      string               `json:"name"`
	Title     string               `json:"title"`
	Type      string               `json:"type"`
	Version   string               `json:"version"`
	Installs  []string             `json:"installs"`
	Variables []InstallAllVariable `json:"variables"`
	// Blocked is set to one of the installAll reasons when the package cannot
	// be installed in bulk, and BlockedBy names the packages that cause it.
	Blocked   string   `json:"blocked,omitempty"`
	BlockedBy []string `json:"blockedBy,omitempty"`
}

// InstallAllPlan lists the packages of a Bait Box that are not installed yet,
// in the order to install them, and counts the ones already installed.
type InstallAllPlan struct {
	Packages  []InstallAllPackage `json:"packages"`
	Installed int                 `json:"installed"`
}

// manifestLookup is the result of one manifest lookup.
type manifestLookup struct {
	m   *registry.Manifest
	err error
}

// installAllRank orders the packages of a plan. A bundle goes first, so the
// packages it references are installed with it and not on their own. A list
// package goes before the assets that use its lists, an OAuth provider before
// the API sender that names it, and a campaign template last, after everything
// it can name.
func installAllRank(pkgType string) int {
	switch pkgType {
	case "bundle":
		return 0
	case "allowdeny":
		return 1
	case "oauthprovider":
		return 2
	case "apisender":
		return 3
	case "template":
		return 5
	default:
		return 4
	}
}

// PlanInstallAll works out what installing every package of a Bait Box, or of
// one namespace when namespace is set, would install and ask for. It reads
// manifests only and installs nothing; the only thing it stores is the copy of
// the package tags. Each package is then installed with
// Install, which runs every check again on the verified archive.
func (s *ContentRegistry) PlanInstallAll(
	ctx context.Context, session *model.Session, registryID *uuid.UUID, namespace string,
) (*InstallAllPlan, error) {
	if _, err := s.authorize(session, "Registry.Browse"); err != nil {
		return nil, err
	}
	reg, err := s.RegistryRepository.GetRegistryByID(ctx, registryID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	client := s.clientFor(reg)
	defer client.CloseIdle()
	info, perr := s.testConnection(ctx, client)
	if perr != nil {
		return nil, connectError(reg.URL, perr)
	}
	if err := s.checkRegistryCompatible(info); err != nil {
		return nil, err
	}
	index, err := client.Index(ctx)
	if err != nil {
		return nil, registryError("could not list the Bait Box packages", err)
	}
	s.syncPackageTags(ctx, registryID, index)
	rows, err := s.RegistryRepository.GetAllInstalledPackages(ctx)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	installed := map[string]bool{}
	for _, ip := range rows {
		if ip.RegistryID != nil && *ip.RegistryID == *registryID {
			installed[ip.PackageID] = true
		}
	}

	plan := &InstallAllPlan{Packages: []InstallAllPackage{}}
	var candidates []registry.PackageSummary
	seen := map[string]bool{}
	for _, p := range index.Packages {
		id := p.Namespace + "/" + p.Name
		if (namespace != "" && p.Namespace != namespace) || seen[id] {
			continue
		}
		seen[id] = true
		if installed[id] {
			plan.Installed++
			continue
		}
		candidates = append(candidates, p)
	}
	if len(candidates) > maxInstallAllPackages {
		return nil, errs.NewValidationError(fmt.Errorf(
			"%d packages are not installed yet and one install all covers at most %d. "+
				"Install one namespace at a time",
			len(candidates), maxInstallAllPackages,
		))
	}

	// read the manifest of every package in scope, then of the packages they
	// reference that are neither installed nor in scope. A package that is not a
	// bundle references only list packages, which reference nothing, so three
	// rounds reach everything an install brings along.
	manifests := map[string]manifestLookup{}
	ids := make([]string, 0, len(candidates))
	for _, p := range candidates {
		ids = append(ids, p.Namespace+"/"+p.Name)
	}
	for round := 0; round < 3 && len(ids) > 0; round++ {
		if len(manifests)+len(ids) > maxInstallAllLookups {
			return nil, errs.NewValidationError(fmt.Errorf(
				"these packages reference too many other packages for one install all. " +
					"Install one namespace at a time",
			))
		}
		found, terr := s.lookupManifests(ctx, client, ids)
		if terr != nil {
			return nil, registryError("could not read the Bait Box packages", terr)
		}
		var next []string
		for _, id := range ids {
			lk := found[id]
			manifests[id] = lk
			if lk.m == nil {
				continue
			}
			for _, d := range lk.m.Dependencies {
				if _, ok := manifests[d.ID]; ok || installed[d.ID] || seen[d.ID] {
					continue
				}
				seen[d.ID] = true
				next = append(next, d.ID)
			}
		}
		ids = next
	}

	for _, p := range candidates {
		plan.Packages = append(plan.Packages, installAllPackage(p, manifests, installed, reg.AllowCodePackages))
	}
	sort.SliceStable(plan.Packages, func(i, j int) bool {
		a, b := plan.Packages[i], plan.Packages[j]
		if ra, rb := installAllRank(a.Type), installAllRank(b.Type); ra != rb {
			return ra < rb
		}
		return a.ID < b.ID
	})
	return plan, nil
}

// lookupManifests reads the manifest of each package id, a few at a time, each
// under registryProbeTimeout. Every id gets its own result. It returns an error
// only when the Bait Box stopped answering, since the lookups left would fail
// the same way and the plan would be wrong.
func (s *ContentRegistry) lookupManifests(
	ctx context.Context, client *registry.Client, ids []string,
) (map[string]manifestLookup, error) {
	out := make(map[string]manifestLookup, len(ids))
	var mu sync.Mutex
	var unreachable atomic.Bool
	var transportErr error
	sem := make(chan struct{}, registryLookupConcurrency)
	var wg sync.WaitGroup
	for _, id := range ids {
		ns, nm := splitPackageID(id)
		if ns == "" || nm == "" {
			mu.Lock()
			out[id] = manifestLookup{err: fmt.Errorf("invalid package id %q", id)}
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(id, ns, nm string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if unreachable.Load() {
				return
			}
			cctx, cancel := context.WithTimeout(ctx, registryProbeTimeout)
			defer cancel()
			m, err := client.GetManifest(cctx, ns, nm)
			mu.Lock()
			defer mu.Unlock()
			if isTransportError(err) {
				unreachable.Store(true)
				if transportErr == nil {
					transportErr = err
				}
				return
			}
			out[id] = manifestLookup{m: m, err: err}
		}(id, ns, nm)
	}
	wg.Wait()
	if transportErr != nil {
		return nil, transportErr
	}
	return out, nil
}

// installAllPackage builds the plan entry of one package: what its install
// brings along, the variables it reads and whether it can be installed in bulk.
// allowCode is the registry setting for packages that run code.
// It follows what planInstall does with the verified archives: the packages the
// root references that are not installed, and the packages those reference.
func installAllPackage(
	p registry.PackageSummary, manifests map[string]manifestLookup, installed map[string]bool, allowCode bool,
) InstallAllPackage {
	id := p.Namespace + "/" + p.Name
	out := InstallAllPackage{
		ID: id, Namespace: p.Namespace, Name: p.Name, Title: p.Title, Type: p.Type, Version: p.Version,
		Installs: []string{}, Variables: []InstallAllVariable{},
	}
	block := func(reason, by string) {
		// the first reason found is kept, with every package that causes it.
		if out.Blocked == "" {
			out.Blocked = reason
		}
		if out.Blocked == reason {
			out.BlockedBy = append(out.BlockedBy, by)
		}
	}
	blockLookup := func(depID string, err error) {
		var se *registry.StatusError
		switch {
		case errors.Is(err, registry.ErrUnauthorized):
			block(installAllRefused, depID)
		case depID != id && errors.As(err, &se) && se.Code == http.StatusNotFound:
			block(installAllBroken, depID)
		default:
			block(installAllUnreadable, depID)
		}
	}
	root := manifests[id]
	if root.m == nil {
		blockLookup(id, root.err)
		return out
	}
	out.Type = root.m.Type
	out.Version = root.m.Version

	pkgs := []*registry.Manifest{root.m}
	planned := map[string]bool{id: true}
	add := func(depID string) *registry.Manifest {
		if planned[depID] || installed[depID] {
			return nil
		}
		planned[depID] = true
		lk := manifests[depID]
		if lk.m == nil {
			blockLookup(depID, lk.err)
			return nil
		}
		pkgs = append(pkgs, lk.m)
		out.Installs = append(out.Installs, depID)
		return lk.m
	}
	var members []*registry.Manifest
	for _, d := range root.m.Dependencies {
		if m := add(d.ID); m != nil {
			members = append(members, m)
		}
	}
	for _, m := range members {
		if m.Type == "bundle" {
			continue
		}
		for _, d := range m.Dependencies {
			add(d.ID)
		}
	}
	share := sharesVariables(root.m)
	// a package that runs code blocks before a report template, since no confirm lifts it
	if !allowCode {
		for _, m := range pkgs {
			if runsCode(m.Type) {
				block(installAllCode, m.ID)
			}
		}
	}
	for _, m := range pkgs {
		if m.Type == "reporttemplate" {
			block(installAllReportTemplate, m.ID)
		}
		for _, v := range m.Variables {
			scope, key := varScopeKey(m.ID, v.Name, share)
			out.Variables = append(out.Variables, InstallAllVariable{
				Variable: v, Scope: scope, Key: key, PackageID: m.ID,
			})
		}
	}
	return out
}
