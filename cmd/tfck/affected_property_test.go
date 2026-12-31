package main

import (
	"math/rand/v2"
	"strconv"
	"testing"
)

// The affected directories must agree with the transitive closure of the call graph, with
// cycles and calls to missing directories included.
func TestAffectedProperty(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		n := 1 + r.IntN(8)
		dirs, dirty := map[string]*configDir{}, map[string]bool{}
		edge := make([][]bool, n)
		for i := range n {
			edge[i] = make([]bool, n)
			if r.IntN(4) > 0 {
				d := &configDir{}
				for j := range n {
					if r.IntN(4) == 0 {
						edge[i][j] = true
						d.calls = append(d.calls, strconv.Itoa(j))
					}
				}
				dirs[strconv.Itoa(i)] = d
			}
			dirty[strconv.Itoa(i)] = r.IntN(5) == 0
		}
		for k := range n {
			for i := range n {
				for j := range n {
					edge[i][j] = edge[i][j] || edge[i][k] && edge[k][j]
				}
			}
		}
		affected := affectedDirs(dirs, dirty)
		for i := range n {
			if dirs[strconv.Itoa(i)] == nil {
				continue
			}
			want := dirty[strconv.Itoa(i)]
			for j := range n {
				want = want || edge[i][j] && dirty[strconv.Itoa(j)]
			}
			if got := affected[strconv.Itoa(i)]; got != want {
				t.Fatalf("root %d: got %v, want %v (%v, dirty %v)", i, got, want, edge, dirty)
			}
		}
	}
}
