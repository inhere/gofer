package config

import (
	"reflect"
	"sync"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

// fillValue sets every exported field below v to a non-zero value (one-element slices and
// maps, allocated pointers), so a clone that shares any of them is detectable.
func fillValue(v reflect.Value, depth int) {
	if depth > 8 {
		return
	}
	switch v.Kind() {
	case reflect.Ptr:
		v.Set(reflect.New(v.Type().Elem()))
		fillValue(v.Elem(), depth+1)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillValue(v.Index(0), depth+1)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		k := reflect.New(v.Type().Key()).Elem()
		if k.Kind() == reflect.String {
			k.SetString("k")
		}
		e := reflect.New(v.Type().Elem()).Elem()
		fillValue(e, depth+1)
		v.SetMapIndex(k, e)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).PkgPath != "" {
				continue
			}
			fillValue(v.Field(i), depth+1)
		}
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	}
}

// sharedPaths lists where a and b (equal values) point at the same memory.
func sharedPaths(a, b reflect.Value, path string, out *[]string, depth int) {
	if depth > 10 {
		return
	}
	switch a.Kind() {
	case reflect.Ptr:
		if a.IsNil() {
			return
		}
		if a.Pointer() == b.Pointer() {
			*out = append(*out, path)
			return
		}
		sharedPaths(a.Elem(), b.Elem(), path, out, depth+1)
	case reflect.Slice:
		if a.Len() == 0 {
			return
		}
		if a.Pointer() == b.Pointer() {
			*out = append(*out, path)
			return
		}
		for i := range a.Len() {
			sharedPaths(a.Index(i), b.Index(i), path+"[]", out, depth+1)
		}
	case reflect.Map:
		if a.IsNil() || a.Len() == 0 {
			return
		}
		if a.Pointer() == b.Pointer() {
			*out = append(*out, path)
			return
		}
		for _, k := range a.MapKeys() {
			sharedPaths(a.MapIndex(k), b.MapIndex(k), path+"{}", out, depth+1)
		}
	case reflect.Struct:
		for i := range a.NumField() {
			if a.Type().Field(i).PkgPath != "" {
				continue
			}
			sharedPaths(a.Field(i), b.Field(i), path+"."+a.Type().Field(i).Name, out, depth+1)
		}
	}
}

// TestCloneSharesNothingWithTheSource fills every exported field of a Config and requires the
// clone to share no pointer, slice or map with it — in particular the runners, roles, leader
// and schedule sections the first widening of Clone left shared.
func TestCloneSharesNothingWithTheSource(t *testing.T) {
	orig := &Config{}
	fillValue(reflect.ValueOf(orig).Elem(), 0)
	clone := orig.Clone()
	assert.Eq(t, orig.Roles, clone.Roles)
	assert.Eq(t, orig.Runners, clone.Runners)

	var shared []string
	sharedPaths(reflect.ValueOf(orig).Elem(), reflect.ValueOf(clone).Elem(), "Config", &shared, 0)
	assert.Empty(t, shared, "the clone shares memory with the source")
}

// TestCloneRolesRunnersLeaderAreIndependent mutates every formerly shared section through
// the clone and expects the source untouched.
func TestCloneRolesRunnersLeaderAreIndependent(t *testing.T) {
	orig := &Config{
		Runners: map[string]RunnerConfig{"w": {Type: "worker"}},
		Roles:   map[string]RoleConfig{"r": {Tags: []string{"a"}, Env: map[string]string{"K": "v"}, SubmitAgents: []string{"x"}}},
		Leader:  &LeaderConfig{},
	}
	clone := orig.Clone()
	clone.Runners["w2"] = RunnerConfig{}
	clone.Roles["r"].Tags[0] = "b"
	clone.Roles["r"].Env["K"] = "changed"
	clone.Roles["r"].SubmitAgents[0] = "y"
	clone.Leader.Enabled = !clone.Leader.Enabled
	assert.Len(t, orig.Runners, 1)
	assert.Eq(t, "a", orig.Roles["r"].Tags[0])
	assert.Eq(t, "v", orig.Roles["r"].Env["K"])
	assert.Eq(t, "x", orig.Roles["r"].SubmitAgents[0])
	assert.Eq(t, orig.Leader.Enabled, !clone.Leader.Enabled)
}

// TestCloneConcurrentWithMutation is for -race: readers clone the shared generation while a
// writer mutates its own clone through nested slices and maps.
func TestCloneConcurrentWithMutation(t *testing.T) {
	orig := &Config{
		Roles:    map[string]RoleConfig{"r": {Tags: []string{"a"}, Env: map[string]string{"K": "v"}}},
		Agents:   map[string]AgentConfig{"a": {Args: []string{"x"}, Env: map[string]string{"K": "v"}}},
		Projects: map[string]ProjectConfig{"p": {AllowedAgents: []string{"a"}}},
		Runners:  map[string]RunnerConfig{"w": {Type: "worker"}},
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				c := orig.Clone()
				c.Roles["r"].Tags[0] = "z"
				c.Roles["r"].Env["K"] = "z"
				c.Agents["a"].Args[0] = "z"
				c.Agents["a"].Env["K"] = "z"
				c.Projects["p"].AllowedAgents[0] = "z"
				c.Runners["n"] = RunnerConfig{}
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				_ = orig.Clone()
			}
		}()
	}
	wg.Wait()
	assert.Eq(t, "a", orig.Roles["r"].Tags[0])
	assert.Eq(t, "x", orig.Agents["a"].Args[0])
}
