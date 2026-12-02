package stage

import (
	"strings"
	"sync"
)

// Reading a document's text at a commit (git show <commit>:./<path>) is the expensive part of
// a review round: every round reads each linked document again, and flows of one project often
// review the same document at the same commit. The text is therefore cached by (repository,
// commit, path) — the commit, not the branch: a branch that moved on makes a new key, so no
// reader ever gets the text of an older HEAD.

// docContentMax caps how many document bodies the cache keeps (one round reads a handful).
const docContentMax = 64

// docContentKey identifies one document at one commit.
type docContentKey struct {
	repo string // the work tree the document lives in
	sha  string // the commit the text was read at
	path string // the document's path inside that work tree
}

// docContentCache is a small LRU of document bodies; the zero value is ready to use.
type docContentCache struct {
	mu sync.Mutex
	m  map[docContentKey]string
	// order holds the keys least recently used first, so eviction takes order[0].
	order []docContentKey
}

// get returns the cached text of k and marks it as used.
func (c *docContentCache) get(k docContentKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	text, ok := c.m[k]
	if !ok {
		return "", false
	}
	c.touch(k)
	return text, true
}

// put stores the text of k, evicting the least recently used entry when the cache is full.
func (c *docContentCache) put(k docContentKey, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = make(map[docContentKey]string, docContentMax)
	}
	if _, ok := c.m[k]; !ok {
		for len(c.order) >= docContentMax {
			delete(c.m, c.order[0])
			c.order = c.order[1:]
		}
		c.order = append(c.order, k)
	} else {
		c.touch(k)
	}
	c.m[k] = text
}

// touch moves k to the most recently used end of order (the caller holds mu).
func (c *docContentCache) touch(k docContentKey) {
	for i, x := range c.order {
		if x != k {
			continue
		}
		c.order = append(append(c.order[:i:i], c.order[i+1:]...), k)
		return
	}
}

// docContentAt is the text of rel at the commit sha of the work tree dir; "" when git cannot
// read it. Answers are cached per (dir, sha, rel), so reading one document twice at one commit
// runs git show once (review rounds of a project repeat this).
func (s *Service) docContentAt(dir, sha, rel string) string {
	k := docContentKey{repo: dir, sha: strings.ToLower(sha), path: rel}
	if text, ok := s.docContent.get(k); ok {
		return text
	}
	out, err := s.gitAt(dir, "show", sha+":./"+rel)
	if err != nil {
		return "" // not cached: a document may still be committed before the next round
	}
	s.docContent.put(k, out)
	return out
}
