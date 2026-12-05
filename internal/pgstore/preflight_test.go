package pgstore_test

import (
	"testing"

	"github.com/ZacxDev/cairn/internal/pgstore"
)

// THE EXPLAIN PRE-FLIGHT'S RULE (`tooBroad`), on plan JSON in PostgreSQL's own `EXPLAIN (FORMAT JSON)`
// shape — node types and nesting copied from plans the Postgres tier produces through `log_units`, the
// costs SYNTHETIC. Which plans real statements get is the Postgres tier's (`TestThePreflight…`); this is
// the rule itself, against every shape it must tell apart.
//
// 🔴 THE COSTS ARE PAIRWISE DISTINCT, AND ONLY THE TWO EQUALITY ROWS SIT ON THE LIMIT, so each mutant of
// the rule moves a DIFFERENT row: dropping the scan clause (root only), dropping the root clause (scan
// only), ignoring the relation, ignoring the node type, not recursing, `>=` for either `>`, or answering
// the first cost instead of the largest.

const preflightLimit = 60000

// scan is a plan node: a scan of `rel` of `kind` at `cost`.
func scan(kind, rel, cost, extra string) string {
	return `{"Node Type": "` + kind + `", "Parent Relationship": "Outer", "Parallel Aware": false, "Async Capable": false,
		"Relation Name": "` + rel + `", "Alias": "u", "Startup Cost": 0.00, "Total Cost": ` + cost + `, "Plan Rows": 1730,
		"Plan Width": 32` + extra + `}`
}

// underTheView is `scan` where `log_units` puts it: an aggregate over the barrier's subquery scan of a hash
// join of the units scan with the owner's sessions. `root` is the plan's own total cost.
func underTheView(root, unitsScan string) string {
	return `[{"Plan": {"Node Type": "Aggregate", "Strategy": "Plain", "Startup Cost": ` + root + `, "Total Cost": ` + root + `,
		"Plan Rows": 1, "Plan Width": 8, "Plans": [
		{"Node Type": "Subquery Scan", "Parent Relationship": "Outer", "Alias": "log_units", "Total Cost": 70100.25,
		 "Filter": "(log_units.text ~~* '%needle%'::text)", "Plans": [
			{"Node Type": "Hash Join", "Parent Relationship": "Subquery", "Join Type": "Inner", "Total Cost": 70090.75,
			 "Hash Cond": "(u.root = s.root)", "Plans": [` + unitsScan + `,
				{"Node Type": "Hash", "Parent Relationship": "Inner", "Total Cost": 91.5, "Plans": [
					` + scan("Seq Scan", "transcript_sessions", "90.5", `, "Filter": "(owner = 'user:usr_fx'::text)"`) + `]}]}]}]}}]`
}

func TestThePreflightRuleRefusesOnlyALargeSequentialScanOfTheUnitsTable(t *testing.T) {
	type row struct {
		name     string
		plan     string
		refused  bool
		wantCost float64
	}
	for _, r := range []row{
		{"a sequential scan of the units over the limit", underTheView("70123.5", scan("Seq Scan", "transcript_units", "69001.25", "")), true, 69001.25},
		{"the same scan under the limit (a small instance)", underTheView("41234.5", scan("Seq Scan", "transcript_units", "41001.75", "")), false, 0},
		{"a scan EXACTLY at the limit is admitted", underTheView("60100.5", scan("Seq Scan", "transcript_units", "60000", "")), false, 0},
		// Another relation's sequential scan over the limit is not the units table's.
		{"a large sequential scan of the sessions", underTheView("93001.5", scan("Seq Scan", "transcript_sessions", "92001.5", "")), false, 0},
		// An INDEX-served read of the units — the full-text and session shapes — however costly.
		{"a costly bitmap heap scan of the units", underTheView("97001.5", scan("Bitmap Heap Scan", "transcript_units", "96001.5",
			`, "Recheck Cond": "(tsv_en @@ '''needl'''::tsquery)", "Plans": [{"Node Type": "Bitmap Index Scan", "Parent Relationship": "Outer",
			"Index Name": "transcript_units_tsv_en_idx", "Total Cost": 812.5}]`)), false, 0},
		{"a costly index scan of the units", underTheView("98001.5", scan("Index Scan", "transcript_units", "97501.5",
			`, "Index Name": "transcript_units_root_at_idx"`)), false, 0},
		// A plan whose ROOT is costly while no scan is: the rule reads scans, not the root.
		{"a costly root over cheap scans", underTheView("530001.5", scan("Seq Scan", "transcript_units", "1201.5", "")), false, 0},
		// A large scan the planner expects to STOP EARLY: a `Limit` whose discounted cost is under the limit —
		// the plan it picks for a common full-text word over the GIN bitmap. Admitted: refusing it refused
		// the remedy the message names (measured, the first draft of this rule).
		{"a large scan under a limit expected to fill early", `[{"Plan": {"Node Type": "Limit", "Total Cost": 1777.5, "Plans": [
			{"Node Type": "Subquery Scan", "Parent Relationship": "Outer", "Total Cost": 71002.5, "Plans": [
				` + scan("Seq Scan", "transcript_units", "71001.5", "") + `]}]}}]`, false, 0},
		// …and the root EXACTLY at the limit is not over it.
		{"a large scan whose root is exactly at the limit", underTheView("60000", scan("Seq Scan", "transcript_units", "72001.5", "")), false, 0},
		// A PARALLEL scan is spelled `Seq Scan` with `Parallel Aware`, two levels deeper under a Gather.
		{"a parallel sequential scan of the units, deep", `[{"Plan": {"Node Type": "Limit", "Total Cost": 77001.5, "Plans": [
			{"Node Type": "Gather", "Parent Relationship": "Outer", "Total Cost": 88111.5, "Plans": [
				{"Node Type": "Hash Join", "Parent Relationship": "Outer", "Total Cost": 88011.5, "Plans": [
					` + scan("Seq Scan", "transcript_units", "66001.5", `, "Parallel Aware": true`) + `,
					{"Node Type": "Hash", "Parent Relationship": "Inner", "Total Cost": 92.5}]}]}]}}]`, true, 66001.5},
		// Two scans over the limit (a self-join): the LARGER cost is the one reported, whichever comes first.
		{"two scans of the units, the larger second", `[{"Plan": {"Node Type": "Hash Join", "Total Cost": 160001.5, "Plans": [
			` + scan("Seq Scan", "transcript_units", "61001.5", "") + `,
			{"Node Type": "Hash", "Parent Relationship": "Inner", "Total Cost": 88501.5, "Plans": [
				` + scan("Seq Scan", "transcript_units", "88001.5", "") + `]}]}}]`, true, 88001.5},
	} {
		cost, refused, err := pgstore.TooBroadForTest([]byte(r.plan), preflightLimit)
		if err != nil {
			t.Errorf("%s: %v", r.name, err)
			continue
		}
		if refused != r.refused || cost != r.wantCost {
			t.Errorf("%s: refused=%v cost=%v, want refused=%v cost=%v", r.name, refused, cost, r.refused, r.wantCost)
		}
	}
	// A plan this rule cannot read is an ERROR, never "not too broad".
	for _, bad := range []string{``, `{}`, `[]`, `[{"Plan": {}}, {"Plan": {}}]`, `[{"Plan": {}}]`, `[{"Plan": {"Node Type": "Seq Scan", "Total Cost": "x"}}]`} {
		if _, refused, err := pgstore.TooBroadForTest([]byte(bad), preflightLimit); err == nil {
			t.Errorf("%q: read as refused=%v with no error", bad, refused)
		}
	}
}
