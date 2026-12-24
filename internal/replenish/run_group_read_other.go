//go:build !darwin

package replenish

func (*runWalk) prepareColdJournals(string) func() { return nil }
