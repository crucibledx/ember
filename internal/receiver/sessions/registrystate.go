package sessions

import (
	"maps"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

// The apply and sync functions copy what the registry learned from native telemetry into the saved state. Each sets
// dirty only when it changes a value, and save writes sessions.json only when something set dirty.

func (c *core) applyParents() {
	for _, s := range c.state.Runs {
		key := registry.Key{Harness: s.Run.Harness, RunID: s.Run.SessionID}
		parent, call, ok := c.registry.Parent(key)
		ref := harness.ParentRef{SessionID: parent.RunID, ToolCallID: call}
		if ok && (s.Run.Parent == nil || *s.Run.Parent != ref) {
			s.Run.Parent = &ref
			c.dirty = true
		}
	}
}
func (c *core) applyRegistryOwners() {
	for _, state := range c.state.Runs {
		if state.Run.Owner != "" {
			continue
		}
		key := registry.Key{Harness: state.Run.Harness, RunID: state.Run.SessionID}
		if owner, ok := c.registry.Owner(key); ok && owner != "" {
			state.Run.Owner = owner
			c.dirty = true
		}
	}
}
func (c *core) applyRegistryWorkIDs() {
	for _, state := range c.state.Runs {
		key := registry.Key{Harness: state.Run.Harness, RunID: state.Run.SessionID}
		if workID, ok := c.registry.WorkID(key); ok && workID != state.NativeWorkID {
			state.NativeWorkID = workID
			c.dirty = true
		}
	}
}
func (c *core) syncNative() {
	for id, state := range c.state.Runs {
		key := registry.Key{Harness: state.Run.Harness, RunID: state.Run.SessionID}
		if at, ok := c.registry.NativeFirst(key); ok && !at.Equal(c.state.Native[id]) {
			c.state.Native[id] = at
			c.dirty = true
		}
		if at, ok := c.registry.NativeLast(key); ok && !at.Equal(c.state.NativeLast[id]) {
			c.state.NativeLast[id] = at
			c.dirty = true
		}
		entry := c.runCache(id)
		calls, revision, changed := c.registry.NativeCallsSince(key, entry.nativeRevision)
		if !changed {
			continue
		}
		entry.nativeRevision = revision
		if !maps.Equal(calls, state.NativeTools) {
			state.NativeTools = calls
			c.dirty = true
		}
	}
}
func (c *core) save() error {
	if !c.dirty {
		return nil
	}
	if err := saveState(c.home, c.state); err != nil {
		return err
	}
	c.dirty = false
	return nil
}
