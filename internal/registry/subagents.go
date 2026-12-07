package registry

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/polarity-dev/mestiere/internal/fsx"
	"github.com/polarity-dev/mestiere/internal/gitx"
	"github.com/polarity-dev/mestiere/internal/naming"
)

// Subagents returns the subagent files in dir at commit that belong to the
// skill installed as name, each entry named by its file name. A missing dir
// has none.
func (m *Mirror) Subagents(commit, dir, name string) ([]fsx.Entry, error) {
	tree, err := m.TreeAt(commit, dir)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return m.subagentsIn(tree, name)
}

func (m *Mirror) subagentsIn(tree, name string) ([]fsx.Entry, error) {
	entries, err := m.lsTree(tree)
	if err != nil {
		return nil, err
	}
	var out []fsx.Entry
	for _, e := range entries {
		if (e.mode == modeFile || e.mode == modeExec) && !fsx.IsHidden(e.path) && naming.OwnsSubagent(name, e.path) {
			out = append(out, fsx.Entry{Path: e.path, Mode: e.mode, OID: e.oid})
		}
	}
	return out, nil
}

// SubagentTrees returns the hash of every set of subagent files the skill
// installed as name has had in dir on any branch or tag, as HashEntries
// computes it. Like HistoricalTrees, it proves a folder holds published files.
func (m *Mirror) SubagentTrees(dir, name string) (map[string]bool, error) {
	key := historyKey{naming.Spec{Skill: name}, "subagents:" + dir}
	if trees, ok := m.history[key]; ok {
		return trees, nil
	}
	out, err := gitx.Run(m.Dir, "rev-list", "--all", "--full-history", "--", dir)
	if err != nil {
		return nil, err
	}
	trees := map[string]bool{}
	if commits := strings.Fields(out); len(commits) > 0 {
		var query bytes.Buffer
		for _, c := range commits {
			fmt.Fprintf(&query, "%s:%s\n", c, dir)
		}
		res, err := gitx.RunInput(m.Dir, &query, "cat-file", "--batch-check")
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, line := range strings.Split(strings.TrimRight(string(res), "\n"), "\n") {
			f := strings.Fields(line)
			if len(f) != 3 || f[1] != "tree" || seen[f[0]] {
				continue
			}
			seen[f[0]] = true
			files, err := m.subagentsIn(f[0], name)
			if err != nil {
				return nil, err
			}
			if len(files) == 0 {
				continue
			}
			h, err := fsx.HashEntries(fsx.FormatOf(f[0]), files)
			if err != nil {
				return nil, err
			}
			trees[h] = true
		}
	}
	if m.history == nil {
		m.history = map[historyKey]map[string]bool{}
	}
	m.history[key] = trees
	return trees, nil
}
