package registry

import "testing"

func TestNativeCallsSinceCopiesOnlyChangedHistory(t *testing.T) {
	r := New()
	key := Key{Harness: "test", RunID: "run"}
	if _, revision, changed := r.NativeCallsSince(key, 0); changed || revision != 0 {
		t.Fatalf("a run without native calls reported revision %d, changed %v", revision, changed)
	}
	r.RestoreNativeTool(key, "call-1", "native-1")
	calls, revision, changed := r.NativeCallsSince(key, 0)
	if !changed || calls["call-1"] != "native-1" {
		t.Fatalf("a restored native call was not reported: %v %v", calls, changed)
	}
	r.RestoreNativeTool(key, "call-1", "native-1")
	if _, _, changed = r.NativeCallsSince(key, revision); changed {
		t.Fatal("restoring the same native call changed the revision")
	}
	r.NativeTool(key, "call-2", "native-2")
	if calls, _, changed = r.NativeCallsSince(key, revision); !changed || len(calls) != 2 {
		t.Fatalf("a new native call was not reported: %v %v", calls, changed)
	}
}
