//go:build race

package world

// The race detector slows the Lua interpreter several times over. A test
// whose subject is a wall-clock budget scales that budget by this factor
// under -race (CI runs this package only with -race), so it still bounds
// the work instead of measuring the shared runner.
const raceBudgetFactor = 10
