package project

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/polarity-dev/mestiere/internal/agents"
	"github.com/polarity-dev/mestiere/internal/gitignore"
)

type State string

const (
	StateOK         State = "ok"
	StateMissing    State = "missing"
	StateOutdated   State = "outdated"
	StateModified   State = "modified"
	StateUnverified State = "unverified"
	StateWrong      State = "wrong"
)

type SkillStatus struct {
	Name     string `json:"name"`
	Registry string `json:"registry"`
	Commit   string `json:"commit"`
	State    State  `json:"state"`
	// Links maps each configured harness ID to the state of its entry.
	Links map[string]State `json:"links"`
	// Subagents maps each configured harness ID that gets the skill's
	// subagents to their state.
	Subagents map[string]State `json:"subagents,omitempty"`
	// Committed is true when a .gitignore exception commits the skill.
	Committed bool `json:"committed"`
}

// LocalSkill is a skill directory mestiere doesn't manage.
type LocalSkill struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Committed bool   `json:"committed"`
	// Origin is OriginCopy, OriginLink or OriginBroken; Target is a link's target.
	Origin string `json:"origin"`
	Target string `json:"target,omitempty"`
}

type Status struct {
	Drift  []string      `json:"drift"`
	Skills []SkillStatus `json:"skills"`
	Local  []LocalSkill  `json:"local"`
	// Global lists skills in the home-level agent directories; Committed is always false.
	Global []LocalSkill `json:"global"`
	// Shadowed lists project skills an agent also finds in the home folder.
	Shadowed []Shadow `json:"shadowed"`
}

func (p *Project) Status() (*Status, error) {
	desired, err := p.desired()
	if err != nil {
		return nil, err
	}
	st := &Status{}
	for _, reg := range p.Manifest.Registries {
		st.Drift = append(st.Drift, drift(reg)...)
	}
	s := p.newSyncer(SyncOptions{DryRun: true}, &Report{}, desired)
	inRepo := p.inRepo()
	committed := func(rel string) bool {
		if !inRepo {
			return false
		}
		ignored, err := gitignore.IsIgnored(p.Root, rel)
		return err == nil && !ignored
	}
	for _, m := range desired {
		dir := filepath.Join(p.canonicalDir(), m.name)
		ss := SkillStatus{
			Name: m.name, Registry: m.reg.Name, Commit: m.entry.Commit,
			State: p.contentStatus(s, agents.CanonicalID, dir, m), Links: map[string]State{},
			Committed: committed(p.rel(dir)),
		}
		for _, a := range p.harnesses() {
			ss.Links[a.ID] = p.linkStatus(s, a, m)
		}
		for _, a := range p.subagentHarnesses() {
			if _, ok := m.entry.Subagents[a.ID]; ok {
				if ss.Subagents == nil {
					ss.Subagents = map[string]State{}
				}
				ss.Subagents[a.ID] = p.subagentStatus(s, a, m)
			}
		}
		st.Skills = append(st.Skills, ss)
	}
	sort.Slice(st.Skills, func(i, j int) bool { return st.Skills[i].Name < st.Skills[j].Name })
	for _, dir := range p.scanDirs() {
		for _, name := range skillEntries(filepath.Join(p.Root, filepath.FromSlash(dir))) {
			if _, ok := desired[name]; ok {
				continue
			}
			rel := path.Join(dir, name)
			origin, target := originOf(filepath.Join(p.Root, filepath.FromSlash(rel)))
			st.Local = append(st.Local, LocalSkill{Name: name, Path: rel, Committed: committed(rel), Origin: origin, Target: target})
		}
	}
	// Harnesses also load skills from the same directories under $HOME.
	if home, err := os.UserHomeDir(); err == nil && !samePath(home, p.Root) {
		for _, dir := range globalDirs() {
			for _, name := range skillEntries(filepath.Join(home, filepath.FromSlash(dir))) {
				origin, target := originOf(filepath.Join(home, filepath.FromSlash(dir), name))
				st.Global = append(st.Global, LocalSkill{Name: name, Path: path.Join("~", dir, name), Origin: origin, Target: target})
			}
		}
	}
	st.Shadowed = p.Shadows()
	return st, nil
}

// skillEntries is skillDirs plus broken links, which are leftovers worth reporting.
func skillEntries(dir string) []string {
	names := skillDirs(dir)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if p := filepath.Join(dir, e.Name()); e.Type()&fs.ModeSymlink != 0 && !strings.HasPrefix(e.Name(), ".") && isBroken(p) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// skillDirs lists the non-hidden directories in dir, following symlinks.
func skillDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || !info.IsDir() {
			continue
		}
		names = append(names, name)
	}
	return names
}

func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// contentStatus checks dir against the copy of m that agent installs.
func (p *Project) contentStatus(s *syncer, agent, dir string, m managed) State {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return StateMissing
	}
	if err != nil || !info.IsDir() {
		return StateWrong
	}
	switch s.classifyFor(agent, dir, m) {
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

func (p *Project) linkStatus(s *syncer, a agents.Agent, m managed) State {
	dst := filepath.Join(p.agentDir(a), m.name)
	src := filepath.Join(p.canonicalDir(), m.name)
	if _, _, own := m.copyFor(a.ID); own {
		return p.contentStatus(s, a.ID, dst, m)
	}
	info, err := os.Lstat(dst)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return StateMissing
	case err != nil:
		return StateWrong
	case info.Mode()&fs.ModeSymlink != 0:
		if readlink(dst) == linkTarget(src, dst) {
			return StateOK
		}
		return StateWrong
	case info.IsDir():
		return p.contentStatus(s, a.ID, dst, m)
	default:
		return StateWrong
	}
}
