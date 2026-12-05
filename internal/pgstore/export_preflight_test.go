// This file exports the EXPLAIN pre-flight's RULE into the package for `preflight_test.go`, which runs
// in the ordinary tier: the rule is a function of a plan's JSON, so it needs no database.
package pgstore

// TooBroadForTest is [tooBroad].
func TooBroadForTest(planJSON []byte, limit float64) (float64, bool, error) {
	return tooBroad(planJSON, limit)
}
