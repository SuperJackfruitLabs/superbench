package remotepolicy

import (
	"sync"
	"testing"
)

func TestLiveSwap(t *testing.T) {
	var nilLive *Live
	if p := nilLive.Load(); p.Coordinators != nil || p.Keys != nil {
		t.Fatal("a nil Live must load the zero Policy", p)
	}
	if p := new(Live).Load(); p.Coordinators != nil || p.Keys != nil {
		t.Fatal("an unset Live must load the zero Policy", p)
	}
	l := NewLive(Policy{Coordinators: []Coordinator{{Name: "a"}}})
	if p := l.Load(); len(p.Coordinators) != 1 || p.Coordinators[0].Name != "a" {
		t.Fatal(p)
	}
	l.Store(Policy{Keys: []Key{{Name: "k"}}})
	if p := l.Load(); len(p.Coordinators) != 0 || len(p.Keys) != 1 {
		t.Fatal(p)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 200 {
				if p := l.Load(); len(p.Keys) > 1 {
					t.Error("torn read", p)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				l.Store(Policy{Keys: []Key{{Name: string(rune('a' + i))}}})
			}
		}()
	}
	wg.Wait()
}
