package proctree

import "testing"

// A nil *Tree is a valid "no containment": the local runner hands one back for a job that
// allows its processes to detach, and every method must tolerate it on every platform.
func TestNilTreeIsInert(t *testing.T) {
	var tree *Tree
	tree.Configure(nil)
	_ = tree.Attach(nil)
	tree.Kill()
	tree.Release()
}
