// Package project implements mestiere's operations on a project with a skills.yaml.
package project

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/polarity-dev/mestiere/internal/agents"
	"github.com/polarity-dev/mestiere/internal/gitignore"
	"github.com/polarity-dev/mestiere/internal/gitx"
	"github.com/polarity-dev/mestiere/internal/manifest"
	"github.com/polarity-dev/mestiere/internal/naming"
	"github.com/polarity-dev/mestiere/internal/registry"
)

const (
	LinkSymlink = "symlink"
	LinkCopy    = "copy"
)

var registryNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

type Project struct {
	Root     string
	Manifest *manifest.Manifest
	// Offline prevents network access; operations that need it fail or are skipped.
	Offline bool
	// Global marks the per-user project rooted at $HOME, where .gitignore rules don't apply.
	Global  bool
	mirrors map[string]*registry.Mirror
	// loaded holds the skill names locked when the manifest was read, before
	// any command changed it.
	loaded map[string]bool
	// committed holds the skill names locked in any committed skills.yaml; nil until needed.
	committed map[string]bool
}

// BuiltinURL is mestiere's own registry, configured in every new global manifest.
const BuiltinURL = "https://github.com/polarity-dev/mestiere.git"

// OpenGlobal opens the per-user manifest, whose skills go to the agent
// directories under $HOME. Without a manifest it starts with mestiere's own
// registry and the agents that already have a directory there.
func OpenGlobal() (*Project, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	p := filepath.Join(globalConfigDir(home), manifest.FileName)
	m, err := manifest.Load(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		m = manifest.New(p)
		m.Agents = homeAgents(home)
		// shortcut: the registry follows its default branch, not the binary's release tag; pin ref to the version if skills ever document unreleased commands.
		m.Registries = []*manifest.Registry{{Name: "mestiere", URL: BuiltinURL, Lock: map[string]manifest.LockEntry{}}}
	case err != nil:
		return nil, err
	}
	proj := newProject(home, m)
	proj.Global = true
	if err := proj.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return proj, nil
}

// globalConfigDir follows XDG_CONFIG_HOME on every platform, like CacheDir.
func globalConfigDir(home string) string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "mestiere")
	}
	return filepath.Join(home, ".config", "mestiere")
}

// homeAgents returns the harnesses with a config directory in home, or all of
// them when none has one, so global installs don't create folders for unused agents.
func homeAgents(home string) []string {
	var ids []string
	for _, a := range agents.Harnesses() {
		if a.GlobalDir != "" && a.Installed(home) {
			ids = append(ids, a.ID)
		}
	}
	if len(ids) == 0 {
		return []string{"claude", "kiro"}
	}
	return ids
}

// inRepo reports whether .gitignore rules govern the project's skill folders.
func (p *Project) inRepo() bool { return !p.Global && gitignore.InRepo(p.Root) }

func Open(start string) (*Project, error) {
	p, err := manifest.Find(start)
	if err != nil {
		return nil, err
	}
	m, err := manifest.Load(p)
	if err != nil {
		return nil, err
	}
	proj := newProject(filepath.Dir(p), m)
	if err := proj.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return proj, nil
}

// Unmanaged returns a read-only view of a directory without skills.yaml, rooted
// at the enclosing git repository because that is where harnesses look for skills.
// Saving it would create a manifest, so callers must only inspect it.
func Unmanaged(start string) (*Project, error) {
	root, err := filepath.Abs(start)
	if err != nil {
		return nil, err
	}
	if top, err := gitx.Run(root, "rev-parse", "--show-toplevel"); err == nil && top != "" {
		root = top
	}
	return newProject(root, manifest.New(filepath.Join(root, manifest.FileName))), nil
}

func newProject(root string, m *manifest.Manifest) *Project {
	return &Project{Root: root, Manifest: m, mirrors: map[string]*registry.Mirror{}, loaded: lockedNames(m)}
}

func lockedNames(m *manifest.Manifest) map[string]bool {
	names := map[string]bool{}
	for _, reg := range m.Registries {
		for name := range reg.Lock {
			names[name] = true
		}
	}
	return names
}

// wasInstalled reports whether mestiere installed name in this project: it was
// in the lock when the manifest was read, or in a committed version of
// skills.yaml, which covers a skill a teammate removed before a pull. A copy
// that matches a published skill but was never locked is someone's own folder.
func (p *Project) wasInstalled(name string) bool {
	if p.loaded[name] {
		return true
	}
	if !p.inRepo() {
		return false
	}
	if p.committed == nil {
		p.committed = map[string]bool{}
		out, err := gitx.Run(p.Root, "log", "--format=%H", "--", manifest.FileName)
		if err != nil {
			return false
		}
		for _, sha := range strings.Fields(out) {
			data, err := gitx.RunInput(p.Root, nil, "show", sha+":./"+manifest.FileName)
			if err != nil {
				continue
			}
			if m, err := manifest.Parse(p.Manifest.Path, data); err == nil {
				maps.Copy(p.committed, lockedNames(m))
			}
		}
	}
	return p.committed[name]
}

// Init creates or updates skills.yaml in dir and ensures the .gitignore rule.
// A nil agentIDs keeps the existing agents.
func Init(dir string, agentIDs []string, link string) (*Project, *Report, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, err
	}
	r := &Report{}
	p := filepath.Join(abs, manifest.FileName)
	var m *manifest.Manifest
	switch _, err := os.Stat(p); {
	case err == nil:
		if m, err = manifest.Load(p); err != nil {
			return nil, nil, err
		}
	case errors.Is(err, fs.ErrNotExist):
		m = manifest.New(p)
		r.Action("create %s", manifest.FileName)
	default:
		return nil, nil, err
	}
	if agentIDs != nil {
		m.Agents = agentIDs
	}
	if link != "" {
		m.Link = link
	}
	proj := newProject(abs, m)
	if err := proj.validate(); err != nil {
		return nil, nil, err
	}
	if err := m.Save(); err != nil {
		return nil, nil, err
	}
	added, warnings, err := gitignore.EnsureRule(abs, proj.ignoreProbes())
	if err != nil {
		return nil, nil, err
	}
	if added {
		r.Action("add %q to .gitignore", gitignore.Rule)
	}
	r.Warnings = append(r.Warnings, warnings...)
	return proj, r, nil
}

func (p *Project) validate() error {
	m := p.Manifest
	if _, err := agents.Resolve(m.Agents); err != nil {
		return err
	}
	switch m.Link {
	case "", LinkSymlink, LinkCopy:
	default:
		return fmt.Errorf("link must be %q or %q, got %q", LinkSymlink, LinkCopy, m.Link)
	}
	seen := map[string]bool{}
	for _, reg := range m.Registries {
		if !registryNameRe.MatchString(reg.Name) {
			return fmt.Errorf("invalid registry name %q: use lowercase letters, digits, - and _", reg.Name)
		}
		if seen[reg.Name] {
			return fmt.Errorf("registry %q is defined twice", reg.Name)
		}
		seen[reg.Name] = true
		if reg.URL == "" {
			return fmt.Errorf("registry %s: url is required", reg.Name)
		}
		if reg.Flat() && len(reg.Exclude) > 0 {
			return fmt.Errorf("registry %s: exclude doesn't apply to the %s layout; list only the skills you want in install", reg.Name, manifest.LayoutSkills)
		}
		switch reg.Layout {
		case "", manifest.LayoutSkills:
		default:
			return fmt.Errorf("registry %s: layout must be %q or unset, got %q", reg.Name, manifest.LayoutSkills, reg.Layout)
		}
		if err := validatePaths(reg); err != nil {
			return fmt.Errorf("registry %s: path: %w", reg.Name, err)
		}
		if err := validateSubagents(reg); err != nil {
			return fmt.Errorf("registry %s: subagents: %w", reg.Name, err)
		}
		for _, raw := range reg.Install {
			if _, err := entrySpec(reg, raw); err != nil {
				return fmt.Errorf("registry %s: install %q: %w", reg.Name, raw, err)
			}
		}
		for _, raw := range reg.Exclude {
			spec, err := naming.ParseSpec(raw)
			if err != nil {
				return fmt.Errorf("registry %s: exclude %q: %w", reg.Name, raw, err)
			}
			if spec.IsNamespace() {
				return fmt.Errorf("registry %s: exclude %q must name a single skill as <namespace>/<skill>", reg.Name, raw)
			}
		}
	}
	return nil
}

// validatePaths checks a registry's path setting: plain relative folders, for
// the store and for agents that get a folder of their own in some scope.
func validatePaths(reg *manifest.Registry) error {
	if len(reg.Paths) > 0 && !reg.Flat() {
		return fmt.Errorf("applies only to the %s layout; mestiere registries keep skills under skills/", manifest.LayoutSkills)
	}
	for _, id := range sortedKeys(reg.Paths) {
		dir := reg.Paths[id]
		if dir == "" || path.IsAbs(dir) || path.Clean(dir) != dir || dir == ".." || strings.HasPrefix(dir, "../") {
			return fmt.Errorf("%s: %q must be a relative folder such as .agents/skills", id, dir)
		}
		if id == manifest.StoreAgent {
			continue
		}
		a, ok := agents.Lookup(id)
		if !ok || a.ID != id {
			return fmt.Errorf("unknown agent %q (supported: %v)", id, append([]string{manifest.StoreAgent}, agents.HarnessIDs()...))
		}
		if a.Dir == "" && a.GlobalDir == "" {
			return fmt.Errorf("%s reads .agents/skills, so it can't have a copy of its own", a.Name)
		}
	}
	return nil
}

// harnesses returns the configured agents that get links in this scope.
func (p *Project) harnesses() []agents.Agent {
	h, _ := agents.Resolve(p.Manifest.Agents)
	var out []agents.Agent
	for _, a := range h {
		if a.LinkDir(p.Global) != "" {
			out = append(out, a)
		}
	}
	return out
}

// linkAgents returns the store and every known agent with a link folder in
// this scope, configured or not, one per folder. Cleanup and listing walk
// these folders; agents that read the store directly have none.
func (p *Project) linkAgents() []agents.Agent {
	seen := map[string]bool{}
	var out []agents.Agent
	for _, a := range agents.Known() {
		if dir := a.LinkDir(p.Global); dir != "" && !seen[dir] {
			seen[dir] = true
			out = append(out, a)
		}
	}
	return out
}

// linkHarnesses is linkAgents without the store.
func (p *Project) linkHarnesses() []agents.Agent { return p.linkAgents()[1:] }

// linkRel is the folder, relative to the root, where a gets links in this scope.
func (p *Project) linkRel(a agents.Agent) string { return a.LinkDir(p.Global) }

func (p *Project) ignoreProbes() []string {
	probes := []string{path.Join(agents.Canonical.Dir, "mestiere-probe")}
	for _, a := range p.harnesses() {
		probes = append(probes, path.Join(p.linkRel(a), "mestiere-probe"))
	}
	return probes
}

// agentDir is where a gets links in this scope. Callers pass only agents from
// harnesses or linkAgents, which always have a link folder.
func (p *Project) agentDir(a agents.Agent) string {
	dir := p.linkRel(a)
	if dir == "" {
		panic("agentDir: " + a.ID + " has no link folder")
	}
	return filepath.Join(p.Root, filepath.FromSlash(dir))
}

func (p *Project) canonicalDir() string { return p.agentDir(agents.Canonical) }

func (p *Project) rel(abs string) string {
	r, err := filepath.Rel(p.Root, abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(r)
}

// resolveURL makes relative local registry paths independent of the working directory.
func (p *Project) resolveURL(url string) string {
	if strings.HasPrefix(url, "./") || strings.HasPrefix(url, "../") {
		return filepath.Join(p.Root, url)
	}
	return url
}

func (p *Project) mirror(reg *manifest.Registry) (*registry.Mirror, error) {
	url := p.resolveURL(reg.URL)
	if m, ok := p.mirrors[url]; ok {
		return m, nil
	}
	m, err := registry.Open(url)
	if err != nil {
		return nil, err
	}
	if reg.Flat() {
		ref := reg.Ref
		m.Follow = &ref
	}
	p.mirrors[url] = m
	return m, nil
}

func (p *Project) fetch(m *registry.Mirror) error {
	if p.Offline {
		if m.Exists() {
			return nil
		}
		return fmt.Errorf("registry %s isn't cached and network access is disabled", m.URL)
	}
	return m.Fetch()
}

func (p *Project) linkMode() string {
	if p.Manifest.Link == "" {
		return LinkSymlink
	}
	return p.Manifest.Link
}

func (p *Project) Save() error { return p.Manifest.Save() }

// pickRegistry returns the named registry, or the only one when name is empty.
func (p *Project) pickRegistry(name string) (*manifest.Registry, error) {
	regs := p.Manifest.Registries
	if name != "" {
		if reg := p.Manifest.Registry(name); reg != nil {
			return reg, nil
		}
		return nil, fmt.Errorf("unknown registry %q", name)
	}
	switch len(regs) {
	case 0:
		return nil, errors.New("no registries configured; add one with `mestiere registry add <name> <url>`")
	case 1:
		return regs[0], nil
	default:
		return nil, errors.New("several registries are configured; choose one with --registry")
	}
}

func (p *Project) fetchRef(reg *manifest.Registry) (*registry.Mirror, string, error) {
	m, err := p.mirror(reg)
	if err != nil {
		return nil, "", err
	}
	if err := p.fetch(m); err != nil {
		return nil, "", err
	}
	commit, err := m.Resolve(reg.Ref)
	if err != nil {
		return nil, "", err
	}
	return m, commit, nil
}

// Catalog lists what a registry offers at its configured ref.
func (p *Project) Catalog(name string) (map[string][]string, error) {
	reg, err := p.pickRegistry(name)
	if err != nil {
		return nil, err
	}
	m, commit, err := p.fetchRef(reg)
	if err != nil {
		return nil, err
	}
	return catalogAt(reg, m, commit)
}

// catalogAt lists reg's skills at commit by namespace; plain skills are under "".
func catalogAt(reg *manifest.Registry, m *registry.Mirror, commit string) (map[string][]string, error) {
	if reg.Flat() {
		return m.PlainCatalog(commit, reg.Root())
	}
	return m.Catalog(commit)
}

type Offered struct {
	Spec        naming.Spec
	Description string
	Installed   bool
}

func (o Offered) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Name          string `json:"name"`
		InstalledName string `json:"installed_name"`
		Description   string `json:"description"`
		Installed     bool   `json:"installed"`
	}{o.Spec.String(), o.Spec.InstalledName(), o.Description, o.Installed})
}

type OfferedNamespace struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Installed reports whether install lists the whole namespace.
	Installed bool      `json:"installed"`
	Skills    []Offered `json:"skills"`
}

type Listing struct {
	Registry   string             `json:"registry"`
	Commit     string             `json:"commit"`
	Namespaces []OfferedNamespace `json:"namespaces"`
}

// Browse lists every namespace and skill a registry offers at its configured
// ref, with descriptions and whether this project has them installed.
func (p *Project) Browse(name string) (*Listing, error) {
	reg, err := p.pickRegistry(name)
	if err != nil {
		return nil, err
	}
	m, commit, err := p.fetchRef(reg)
	if err != nil {
		return nil, err
	}
	catalog, err := catalogAt(reg, m, commit)
	if err != nil {
		return nil, err
	}
	var namespaces []string
	var specs []naming.Spec
	for ns, skills := range catalog {
		namespaces = append(namespaces, ns)
		for _, s := range skills {
			specs = append(specs, naming.Spec{Namespace: ns, Skill: s})
		}
	}
	sort.Strings(namespaces)
	sort.Slice(specs, func(i, j int) bool { return specs[i].String() < specs[j].String() })
	nsDescriptions, err := m.NamespaceDescriptions(commit, namespaces)
	if err != nil {
		return nil, err
	}
	descriptions, err := m.Descriptions(commit, specs, reg.Root())
	if err != nil {
		return nil, err
	}
	l := &Listing{Registry: reg.Name, Commit: commit}
	index := map[string]int{}
	for i, ns := range namespaces {
		index[ns] = i
		l.Namespaces = append(l.Namespaces, OfferedNamespace{
			Name: ns, Description: nsDescriptions[ns],
			Installed: hasSpec(reg, reg.Install, naming.Spec{Namespace: ns}),
		})
	}
	for _, s := range specs {
		_, installed := reg.Lock[s.InstalledName()]
		n := &l.Namespaces[index[s.Namespace]]
		n.Skills = append(n.Skills, Offered{Spec: s, Description: descriptions[s], Installed: installed})
	}
	return l, nil
}

func (p *Project) AddRegistry(name, url, ref string) error {
	if p.Manifest.Registry(name) != nil {
		return fmt.Errorf("registry %q already exists", name)
	}
	p.Manifest.Registries = append(p.Manifest.Registries, &manifest.Registry{
		Name: name, URL: url, Ref: ref, Lock: map[string]manifest.LockEntry{},
	})
	if err := p.validate(); err != nil {
		p.Manifest.RemoveRegistry(name)
		return err
	}
	if err := p.detectLayout(p.Manifest.Registry(name)); err != nil {
		p.Manifest.RemoveRegistry(name)
		return err
	}
	return p.Save()
}

// plainRoots are the folders, tried in order, where a registry without
// registry.yaml keeps the skills installed into the store.
var plainRoots = []string{"skills", ".agents/skills"}

// detectLayout fetches a new registry and records whether it has the
// vercel/skills layout: no registry.yaml, and skills at <root>/<name>/SKILL.md
// for one of plainRoots. It also records the agents whose skills folder holds
// copies of the same skills, such as .claude/skills. It looks through a
// followed mirror first, so a large project such as vercel/next.js is never
// mirrored in full.
func (p *Project) detectLayout(reg *manifest.Registry) error {
	if p.Offline {
		return nil
	}
	reg.Layout = manifest.LayoutSkills
	delete(p.mirrors, p.resolveURL(reg.URL))
	m, commit, err := p.fetchRef(reg)
	if err != nil {
		reg.Layout = ""
		return fmt.Errorf("registry %s: %w", reg.Name, err)
	}
	isMestiere, err := m.HasRegistryFile(commit)
	if err != nil {
		return err
	}
	if !isMestiere {
		for _, root := range plainRoots {
			catalog, err := m.PlainCatalog(commit, root)
			if err != nil {
				return err
			}
			if len(catalog[""]) == 0 {
				continue
			}
			paths, err := agentCopies(m, commit, root, catalog[""])
			if err != nil {
				return err
			}
			reg.Paths = paths
			reg.Subagents, err = subagentFolders(m, commit, catalog[""])
			return err
		}
		reg.Layout = ""
		return fmt.Errorf("registry %s has no registry.yaml and no skills in skills/ or .agents/skills/", reg.Name)
	}
	reg.Layout = ""
	delete(p.mirrors, p.resolveURL(reg.URL))
	if m.Follow != nil && m.Partial() {
		// A mestiere registry is mirrored in full; the next fetch clones it again.
		return os.RemoveAll(m.Dir)
	}
	return nil
}

// agentCopies returns the path setting for a registry whose store skills are
// under root: nil for the default, otherwise root plus every agent folder
// that has a copy of at least one of skills.
func agentCopies(m *registry.Mirror, commit, root string, skills []string) (map[string]string, error) {
	paths := map[string]string{}
	for _, a := range agents.Harnesses() {
		dir := cmp.Or(a.Dir, a.GlobalDir)
		if dir == "" || dir == root {
			continue
		}
		catalog, err := m.PlainCatalog(commit, dir)
		if err != nil {
			return nil, err
		}
		for _, s := range catalog[""] {
			if contains(skills, s) {
				paths[a.ID] = dir
				break
			}
		}
	}
	if len(paths) == 0 && root == "skills" {
		return nil, nil
	}
	paths[manifest.StoreAgent] = root
	return paths, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func without(list []string, drop func(string) bool) []string {
	var out []string
	for _, v := range list {
		if !drop(v) {
			out = append(out, v)
		}
	}
	return out
}
