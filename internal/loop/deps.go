package loop

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// dependencyErrors finds unknown needs and cycles across the catalog. Keys are
// job file names so status and the daemon can report the file to fix.
func dependencyErrors(entries []catalogEntry) map[string]string {
	problems := map[string]string{}
	byID := map[string]job{}
	for _, entry := range entries {
		if entry.err == nil {
			if _, seen := byID[entry.job.ID]; !seen {
				byID[entry.job.ID] = entry.job
			}
		}
	}
	var ids []string
	for _, entry := range entries {
		if entry.err != nil {
			continue
		}
		if !slices.Contains(ids, entry.job.ID) {
			ids = append(ids, entry.job.ID)
		}
		for _, need := range entry.job.Needs {
			if _, ok := byID[need]; !ok {
				problems[entry.name] = fmt.Sprintf("needs unknown job %q", need)
				break
			}
		}
	}
	// Kahn's algorithm: whatever is left has a dependency cycle.
	indegree := map[string]int{}
	dependents := map[string][]string{}
	for _, id := range ids {
		indegree[id] = 0
	}
	for _, id := range ids {
		for _, need := range byID[id].Needs {
			if _, ok := byID[need]; !ok {
				continue
			}
			indegree[id]++
			dependents[need] = append(dependents[need], id)
		}
	}
	var queue []string
	for _, id := range ids {
		if indegree[id] == 0 {
			queue = append(queue, id)
		}
	}
	placed := map[string]bool{}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		placed[id] = true
		for _, next := range dependents[id] {
			indegree[next]--
			if indegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	var cycle []string
	for _, id := range ids {
		if !placed[id] {
			cycle = append(cycle, id)
		}
	}
	sort.Strings(cycle)
	if len(cycle) > 0 {
		message := "dependency cycle involving " + strings.Join(cycle, ", ")
		for _, entry := range entries {
			if entry.err == nil && problems[entry.name] == "" && slices.Contains(cycle, entry.job.ID) {
				problems[entry.name] = message
			}
		}
	}
	return problems
}

// needsReady reports whether every needed job has a successful most recent run
// that finished after this job started, or before it ever ran.
func (a application) needsReady(j job) bool {
	if len(j.Needs) == 0 {
		return true
	}
	var lastStart time.Time
	if err := a.files.recent(j.ID, func(r runRecord) bool {
		if r.Result == "missed" || r.Result == "skipped" || r.Interim {
			return true
		}
		lastStart = r.StartedAt
		return false
	}); err != nil {
		return false
	}
	for _, need := range j.Needs {
		var latest runRecord
		found := false
		if err := a.files.recent(need, func(r runRecord) bool {
			if r.Result == "missed" || r.Result == "skipped" || r.Interim {
				return true
			}
			latest, found = r, true
			return false
		}); err != nil || !found {
			return false
		}
		if latest.result() != "ok" || !latest.FinishedAt.After(lastStart) {
			return false
		}
	}
	return true
}
