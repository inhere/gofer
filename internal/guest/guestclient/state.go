package guestclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/inhere/gofer/internal/privfile"
)

// stateDir is where the state files live: <user config dir>/gofer-guest unless Options.Dir says so.
func (c *Client) stateDir() (string, error) {
	if c.dir != "" {
		return c.dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("guest: no user config directory to keep state in: %w", err)
	}
	return filepath.Join(base, "gofer-guest"), nil
}

func (c *Client) statePath(group string) (string, error) {
	if !validGroupID(group) {
		return "", errors.New("guest: malformed group id")
	}
	dir, err := c.stateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, group+".json"), nil
}

// save writes the state of one group to <dir>/<group>.json, readable by the current user alone. The
// file is written beside its destination, secured, and renamed over it, so a reader never sees a
// half-written token and a crash leaves the old file.
func (c *Client) save(st State) error {
	path, err := c.statePath(st.Group)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), st.Group+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil && !errors.Is(err, os.ErrInvalid) {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := privfile.Secure(name, privfile.Full); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func (c *Client) forget(group string) error {
	path, err := c.statePath(group)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// States lists the joined groups known on this machine, by group id.
func (c *Client) States() ([]State, error) {
	dir, err := c.stateDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []State
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var st State
		if json.Unmarshal(raw, &st) != nil || st.Token == "" || st.Group != strings.TrimSuffix(e.Name(), ".json") {
			continue
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Group < out[j].Group })
	return out, nil
}

// Pick returns the state of the named group, or of the only joined group when group is "". With
// several joined groups and no name it is ErrAmbiguous; with none, ErrNoState.
func (c *Client) Pick(group string) (State, error) {
	if group != "" {
		path, err := c.statePath(group)
		if err != nil {
			return State{}, err
		}
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return State{}, ErrNoState
		}
		if err != nil {
			return State{}, err
		}
		var st State
		if err := json.Unmarshal(raw, &st); err != nil || st.Token == "" {
			return State{}, fmt.Errorf("guest: the state file of %s is unreadable", group)
		}
		return st, nil
	}
	all, err := c.States()
	if err != nil {
		return State{}, err
	}
	switch len(all) {
	case 0:
		return State{}, ErrNoState
	case 1:
		return all[0], nil
	}
	return State{}, ErrAmbiguous
}
