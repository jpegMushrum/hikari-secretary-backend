package administrators

import (
	"errors"
	"testing"
)

func TestOwnerAccessDoesNotDependOnDatabase(t *testing.T) {
	ctx := t.Context()
	s := New(nil, 42)
	if ok, err := s.IsAdmin(ctx, 42); err != nil || !ok {
		t.Fatalf("owner access = %t, %v", ok, err)
	}
	for _, grant := range []bool{false, true} {
		for _, ids := range [][2]int64{{42, 42}, {11, 42}, {11, 12}, {0, 12}} {
			if err := s.Set(ctx, ids[0], ids[1], grant); !errors.Is(err, ErrForbidden) {
				t.Fatalf("Set(%v, %t) = %v, want forbidden", ids, grant, err)
			}
		}
	}
	if ok, err := New(nil, 0).IsAdmin(ctx, 0); err != nil || ok {
		t.Fatalf("unconfigured owner access = %t, %v", ok, err)
	}
}
