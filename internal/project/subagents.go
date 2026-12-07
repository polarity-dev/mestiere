package project

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/polarity-dev/mestiere/internal/agents"
	"github.com/polarity-dev/mestiere/internal/fsx"
	"github.com/polarity-dev/mestiere/internal/gitignore"
	"github.com/polarity-dev/mestiere/internal/manifest"
	"github.com/polarity-dev/mestiere/internal/naming"
	"github.com/polarity-dev/mestiere/internal/registry"
)

// Subagents are agent definition files a skill relies on, such as Claude
// Code's .claude/agents/<skill>-reviewer.md. They live in a folder shared
// with the user's own subagents, so a skill owns only the files named after
// it (naming.OwnsSubagent), and those files are hashed together as one tree.

func validateSubagents(reg *manifest.Registry) error {
	if len(reg.Subagents) > 0 && !reg.Flat() {
		return fmt.Errorf("applies only to the %s layout", manifest.LayoutSkills)
	}
	for _, id := range sortedKeys(reg.Subagents) {
		dir := reg.Subagents[id]
		if dir == "" || path.IsAbs(dir) || path.Clean(dir) != dir || dir == ".." || strings.HasPrefix(dir, "../") {
			return fmt.Errorf("%s: %q must be a relative folder such as .claude/agents", id, dir)
		}
		a, ok := agents.Lookup(id)
		if !ok || a.ID != id || (a.SubagentDir == "" && a.GlobalSubagentDir == "") {
			return fmt.Errorf("%s doesn't load subagents; supported: %v", id, subagentIDs())
		}
	}
	return nil
}

func subagentIDs() []string {
	var ids []string
	for _, a := range agents.Harnesses() {
		if a.SubagentDir != "" || a.GlobalSubagentDir != "" {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

// subagentFolders returns the agent folders of a registry that hold subagents
// of at least one of skills.
func subagentFolders(m *registry.Mirror, commit string, skills []string) (map[string]string, error) {
	out := map[string]string{}
	for _, a := range agents.Harnesses() {
		dir := cmp.Or(a.SubagentDir, a.GlobalSubagentDir)
		if dir == "" {
			continue
		}
		for _, s := range skills {
			files, err := m.Subagents(commit, dir, s)
			if err != nil {
				return nil, err
			}
			if len(files) > 0 {
				out[a.ID] = dir
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// lockSubagents records the subagents of skill at commit for every agent
// folder of reg. A file two skills of the catalog could own is an error,
// since installing one would look like a local change to the other.
func lockSubagents(m *registry.Mirror, reg *manifest.Registry, commit string, skill naming.Spec, catalog []string) (map[string]manifest.AgentLock, error) {
	var out map[string]manifest.AgentLock
	name := skill.InstalledName()
	for _, id := range sortedKeys(reg.Subagents) {
		dir := reg.Subagents[id]
		files, err := m.Subagents(commit, dir, name)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			continue
		}
		for _, f := range files {
			for _, other := range catalog {
				if other != name && naming.OwnsSubagent(other, f.Path) {
					return nil, fmt.Errorf("subagent %s/%s is named after both %s and %s; rename it", dir, f.Path, name, other)
				}
			}
		}
		tree, err := fsx.HashEntries(fsx.FormatOf(commit), files)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]manifest.AgentLock{}
		}
		out[id] = manifest.AgentLock{Path: dir, Tree: tree}
	}
	return out, nil
}

// subagentsMatch reports whether e's subagents come from reg's current folders.
func subagentsMatch(reg *manifest.Registry, e manifest.LockEntry) bool {
	for id, v := range e.Subagents {
		if reg.Subagents[id] != v.Path {
			return false
		}
	}
	return true
}

// subagentHarnesses returns the configured agents that load subagents in this scope.
func (p *Project) subagentHarnesses() []agents.Agent {
	h, _ := agents.Resolve(p.Manifest.Agents)
	var out []agents.Agent
	for _, a := range h {
		if a.Subagents(p.Global) != "" {
			out = append(out, a)
		}
	}
	return out
}

// allSubagentHarnesses returns every known agent with a subagent folder in
// this scope, configured or not, one per folder.
func (p *Project) allSubagentHarnesses() []agents.Agent {
	seen := map[string]bool{}
	var out []agents.Agent
	for _, a := range agents.Harnesses() {
		if dir := a.Subagents(p.Global); dir != "" && !seen[dir] {
			seen[dir] = true
			out = append(out, a)
		}
	}
	return out
}

func (p *Project) subagentDir(a agents.Agent) string {
	return filepath.Join(p.Root, filepath.FromSlash(a.Subagents(p.Global)))
}

// everInstalled lists every name wasInstalled accepts.
func (p *Project) everInstalled() []string {
	p.wasInstalled("") // loads the committed locks
	names := maps.Clone(p.loaded)
	maps.Copy(names, p.committed)
	return sortedKeys(names)
}

// ownedFiles lists the regular files in dir that belong to the skill installed as name.
func ownedFiles(dir, name string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && !fsx.IsHidden(e.Name()) && naming.OwnsSubagent(name, e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// subagentState classifies the files of name in dir for agent: current when
// they match want ("" for none), published when they match a version some
// registry published for agent.
func (s *syncer) subagentState(agent, name, dir string, files []string, want string, regs []*manifest.Registry) contentState {
	if want != "" {
		h, err := fsx.FilesHash(dir, files, fsx.FormatOf(want))
		if err != nil {
			return stateForeign
		}
		if h == want {
			return stateCurrent
		}
	}
	result := stateForeign
	for _, reg := range regs {
		folder, ok := reg.Subagents[agent]
		if !ok {
			continue
		}
		mirror, err := s.p.mirror(reg)
		if err == nil && !mirror.Exists() {
			err = s.p.fetch(mirror)
		}
		var trees map[string]bool
		if err == nil {
			trees, err = mirror.SubagentTrees(folder, name)
		}
		if err != nil {
			result = stateUnverifiable
			continue
		}
		h, err := fsx.FilesHash(dir, files, mirror.ObjectFormat())
		if err != nil {
			return stateForeign
		}
		if trees[h] {
			return statePublished
		}
	}
	return result
}

func (s *syncer) ensureSubagents(a agents.Agent, m managed) {
	v, ok := m.entry.Subagents[a.ID]
	if !ok || s.failed[m.name] {
		return
	}
	dir := s.p.subagentDir(a)
	rel := path.Join(a.Subagents(s.p.Global), m.name) + "*"
	files, err := ownedFiles(dir, m.name)
	if err != nil {
		s.r.Problem("%s: %v", rel, err)
		return
	}
	install := func() error { return s.installSubagents(m, dir, files, v) }
	switch {
	case len(files) == 0:
		s.do(fmt.Sprintf("install %s's subagents of %s at %s", a.Name, m.name, registry.Short(m.entry.Commit)), install)
	default:
		switch s.subagentState(a.ID, m.name, dir, files, v.Tree, []*manifest.Registry{m.reg}) {
		case stateCurrent:
		case statePublished:
			s.do(fmt.Sprintf("update %s to %s", rel, registry.Short(m.entry.Commit)), install)
		case stateUnverifiable:
			if s.opts.Force {
				s.do("overwrite "+rel, install)
			} else {
				s.r.Problem("%s differ from the lock and the registry cache isn't available to check them; use --force to overwrite", rel)
			}
		default:
			if s.opts.Force {
				s.do("overwrite local changes in "+rel, install)
			} else {
				s.r.Problem("%s have local changes; use --force to overwrite them", rel)
			}
		}
	}
	s.ensureIgnored(a, m.name)
}

// installSubagents replaces the files of m in dir with the locked ones.
func (s *syncer) installSubagents(m managed, dir string, existing []string, v manifest.AgentLock) error {
	mirror, err := s.lockedMirror(m)
	if err != nil {
		return err
	}
	files, err := mirror.Subagents(m.entry.Commit, v.Path, m.name)
	if err != nil {
		return err
	}
	if h, err := fsx.HashEntries(fsx.FormatOf(v.Tree), files); err != nil || h != v.Tree {
		return fmt.Errorf("subagents of %s in %s at %s don't match the locked tree %s (run `mestiere update %s`)",
			m.name, v.Path, registry.Short(m.entry.Commit), registry.Short(v.Tree), m.name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	staged, err := fsx.TempSibling(filepath.Join(dir, m.name))
	if err != nil {
		return err
	}
	defer os.RemoveAll(staged)
	if err := mirror.WriteContent(&registry.Content{Entries: files}, staged); err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, f := range files {
		keep[f.Path] = true
		if err := os.Rename(filepath.Join(staged, f.Path), filepath.Join(dir, f.Path)); err != nil {
			return err
		}
	}
	for _, f := range existing {
		if !keep[f] {
			if err := os.Remove(filepath.Join(dir, f)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ensureIgnored keeps installed subagent files out of git, like installed skills.
func (s *syncer) ensureIgnored(a agents.Agent, name string) {
	if !s.p.inRepo() {
		return
	}
	patterns := naming.SubagentPatterns(a.Subagents(false), name)
	missing, err := gitignore.Missing(s.p.Root, patterns)
	if err != nil || len(missing) == 0 {
		return
	}
	s.do(fmt.Sprintf("add %s to .gitignore", strings.Join(missing, " ")), func() error {
		_, err := gitignore.Ignore(s.p.Root, missing)
		return err
	})
}

// removeSubagents deletes the files of name in a's folder and their ignore patterns.
func (s *syncer) removeSubagents(a agents.Agent, name string, files []string, why string) {
	dir := s.p.subagentDir(a)
	rel := path.Join(a.Subagents(s.p.Global), name) + "*"
	s.do(fmt.Sprintf("remove %s%s", rel, why), func() error {
		for _, f := range files {
			if err := os.Remove(filepath.Join(dir, f)); err != nil {
				return err
			}
		}
		if s.p.inRepo() {
			_, err := gitignore.Unignore(s.p.Root, naming.SubagentPatterns(a.Subagents(false), name))
			return err
		}
		return nil
	})
}

// cleanSubagents removes published subagent files of skills that no longer
// provide subagents to a, because the skill left the lock, its registry
// dropped them, or a isn't configured.
func (s *syncer) cleanSubagents(a agents.Agent, configured bool) {
	dir := s.p.subagentDir(a)
	for _, name := range s.p.everInstalled() {
		if s.excluded[name] {
			continue
		}
		m, desired := s.desired[name]
		_, locked := m.entry.Subagents[a.ID]
		if desired && locked && configured {
			continue
		}
		files, err := ownedFiles(dir, name)
		if err != nil || len(files) == 0 {
			continue
		}
		want := ""
		if locked {
			want = m.entry.Subagents[a.ID].Tree
		}
		switch s.subagentState(a.ID, name, dir, files, want, s.p.Manifest.Registries) {
		case stateCurrent, statePublished:
			why := fmt.Sprintf(" (no longer in %s)", manifest.FileName)
			if desired && !configured {
				why = fmt.Sprintf(" (agent %s isn't configured)", a.ID)
			}
			s.removeSubagents(a, name, files, why)
		case stateUnverifiable:
			s.r.Warn("can't check %s/%s* against its registry; leaving them in place", a.Subagents(s.p.Global), name)
		}
	}
}

// uninstallSubagents deletes the subagent files of a skill leaving the lock,
// unless they have local changes.
func (s *syncer) uninstallSubagents(m managed, force bool) {
	for _, a := range s.p.allSubagentHarnesses() {
		dir := s.p.subagentDir(a)
		files, err := ownedFiles(dir, m.name)
		if err != nil || len(files) == 0 {
			continue
		}
		want := ""
		if v, ok := m.entry.Subagents[a.ID]; ok {
			want = v.Tree
		}
		st := s.subagentState(a.ID, m.name, dir, files, want, []*manifest.Registry{m.reg})
		if st == stateCurrent || st == statePublished || force {
			s.removeSubagents(a, m.name, files, "")
		} else {
			s.r.Warn("kept %s/%s* because they have local changes", a.Subagents(s.p.Global), m.name)
		}
	}
}

// subagentStatus reports the state of m's subagents for a.
func (p *Project) subagentStatus(s *syncer, a agents.Agent, m managed) State {
	v := m.entry.Subagents[a.ID]
	dir := p.subagentDir(a)
	files, err := ownedFiles(dir, m.name)
	switch {
	case err != nil:
		return StateWrong
	case len(files) == 0:
		return StateMissing
	}
	switch s.subagentState(a.ID, m.name, dir, files, v.Tree, []*manifest.Registry{m.reg}) {
	case stateCurrent:
		return StateOK
	case statePublished:
		return StateOutdated
	case stateUnverifiable:
		return StateUnverified
	default:
		return StateModified
	}
}
