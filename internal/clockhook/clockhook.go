// Package clockhook is the door through which a job run on a test clock tells bitetest.Clock that it
// is going, so Clock.Settle can wait for it (the readable-API study, D7). bitetest sets Hold when it
// is imported; the core calls it. It is internal so that no application can reach it.
package clockhook

// Hold marks one run of a job that a timer of clk started, and returns the function that marks it
// ended. It returns nil when clk is not a bitetest.Clock, and is nil when bitetest is not linked.
var Hold func(clk any) (release func())

// Run is Hold that never returns nil: a function that does nothing when clk is not a test clock.
func Run(clk any) func() {
	if Hold != nil {
		if r := Hold(clk); r != nil {
			return r
		}
	}
	return func() {}
}
