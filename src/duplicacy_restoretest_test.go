package duplicacy

import (
	"reflect"
	"testing"
)

func TestRestoreTestPickRevisions(t *testing.T) {
	revs := []int{9, 3, 7, 1, 5, 11}
	cases := []struct {
		n    int
		want int // number picked
	}{{0, 0}, {1, 1}, {2, 2}, {3, 3}, {6, 6}, {10, 6}}
	for _, c := range cases {
		got := RestoreTestPickRevisions("id", revs, c.n, "seed")
		if len(got) != c.want {
			t.Fatalf("n=%d: got %v", c.n, got)
		}
		if c.n >= 1 && got[len(got)-1] != 11 {
			t.Fatalf("n=%d: latest missing in %v", c.n, got)
		}
		if c.n >= 2 && got[0] != 1 {
			t.Fatalf("n=%d: oldest missing in %v", c.n, got)
		}
		seen := map[int]bool{}
		for _, r := range got {
			if seen[r] {
				t.Fatalf("n=%d: duplicate in %v", c.n, got)
			}
			seen[r] = true
		}
	}
	if !reflect.DeepEqual(RestoreTestPickRevisions("id", revs, 4, "s"), RestoreTestPickRevisions("id", revs, 4, "s")) {
		t.Fatal("same seed, different picks")
	}
	for _, c := range []struct {
		revs []int
		n    int
		want []int
	}{{[]int{4}, 3, []int{4}}, {[]int{4, 8}, 3, []int{4, 8}}, {[]int{4, 8}, 1, []int{8}}, {nil, 3, nil}} {
		if got := RestoreTestPickRevisions("id", c.revs, c.n, "s"); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%v n=%d: got %v, want %v", c.revs, c.n, got, c.want)
		}
	}
}
