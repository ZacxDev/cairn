#!/usr/bin/env python3
"""The capability ledger is a GATE, and this file is what makes it one.

`testlib/capability_ledger.py` declares what cairn can do and on which surfaces.
Nothing about a declaration is load-bearing until something fails when it stops
being true, so the ledger is compared against surfaces DISCOVERED from the code — the
Go client's own verb table (`cairn -verbs`) and the Go server's own route table
(`cairn-server -routes`) — in BOTH directions: a verb or a route that appears without
a row, and a row whose verb or route has been deleted.

🔴 WHAT EACH GUARD OWNS, because a message that claims the wrong thing is how a
reader stops looking:

  * `TestTheRowShapeIsEnforced` proves the VALIDATOR is live. Those are invariant
    guards — no bug ever wrote a row with an unexplained absence, because the
    dataclass has refused one since the hour it was written.
  * `TestTheComparators` proves the two comparisons can go RED in every direction and
    GREEN on the matching case, on synthetic sets — this tier has no Go toolchain.
  * `TestTheFlakeListsAreTheLedger` pins `flake.nix`'s two hand lists (what the nix
    checks diff the binaries' output against) to the ledger, so neither is free text.
  * The comparison against the RUNNING binaries is `tests/test_go_client_ledgers.py`,
    in the `go` job, which REFUSES a skip there.

(Until the Python client was retired this file read the Python argparse parser and
the Python server's dispatch tables, and the Go side was checked only for rows marked
Go-only. That mark was folded and these comparisons re-pointed at the binaries —
the retirement ledger, `claudedocs/plan-cairn-v1-event-log.md` §6.3, said "re-pointed, NOT deleted".)
"""

from __future__ import annotations

import re

import pytest

from testlib.capability_ledger import (
    LEDGER,
    READS,
    REPO,
    WRITES,
    Capability,
    ledger_route_names,
    ledger_verbs,
    normalise_path,
    parse_verbs_table,
    route_problems,
    verb_problems,
)


# =============================================================================
# The row shape. INVARIANT GUARDS: they pin what `Capability.__post_init__` has
# refused since it was written, not a defect anything ever shipped.
# =============================================================================

class TestTheRowShapeIsEnforced:
    """Invariant guards over the validator that makes the ledger's asymmetries
    honest. Not regression coverage — no bug ever violated these; they exist so
    that deleting the validator fails a test instead of silently allowing a row
    that records a missing surface without recording why."""

    def test_a_row_with_no_cli_verb_must_say_why(self):
        with pytest.raises(ValueError, match="must say why"):
            Capability(name="x", effect=READS, cli=None, route=("GET", "/x"))

    def test_a_row_WITH_a_cli_verb_must_not_explain_an_absence(self):
        """The other direction, which matters more than it looks: a stale
        `no_cli_because` left behind when a verb was added is a row that reads as
        a declared gap while the gap is closed."""
        with pytest.raises(ValueError, match="must say why"):
            Capability(
                name="x", effect=READS, cli="x", route=("GET", "/x"),
                no_cli_because="stale",
            )

    def test_a_row_with_no_route_must_say_why(self):
        with pytest.raises(ValueError, match="no route must say why"):
            Capability(name="x", effect=READS, cli="x", route=None)

    def test_a_row_reachable_on_NO_surface_is_refused(self):
        with pytest.raises(ValueError, match="reachable on NO surface"):
            Capability(
                name="x", effect=READS, cli=None, route=None,
                no_cli_because="a", no_route_because="b",
            )

    def test_the_effect_axis_takes_only_reads_or_writes(self):
        with pytest.raises(ValueError, match="is not reads/writes"):
            Capability(name="x", effect="maybe", cli="x", route=("GET", "/x"))

    def test_every_capability_name_is_unique(self):
        names = [row.name for row in LEDGER]
        assert len(names) == len(set(names)), (
            f"two rows share a name: {sorted({n for n in names if names.count(n) > 1})}"
            f" — the name is the capability's identity, so a duplicate makes one "
            f"of the two unaddressable"
        )

    def test_no_cli_verb_is_claimed_by_two_rows(self):
        verbs = [row.cli for row in LEDGER if row.cli is not None]
        assert len(verbs) == len(set(verbs)), (
            f"a verb appears on two rows: "
            f"{sorted({v for v in verbs if verbs.count(v) > 1})}. One verb cannot "
            f"be two capabilities; a route can be (see the PUT row), a verb cannot."
        )

    def test_a_route_named_by_more_than_one_row_says_what_discriminates_them(self):
        """🔴 THE ASYMMETRY THAT IS ALLOWED, KEPT HONEST. `PUT …/entry/<scope>/
        <ref>` carries both `replace-entry` and `create-entry`, deliberately. What must not happen is a second row quietly landing
        on an existing route with nothing saying how a caller picks between them.
        """
        by_route: dict[tuple[str, str], list[Capability]] = {}
        for row in LEDGER:
            if row.route is not None:
                key = (row.route[0], normalise_path(row.route[1]))
                by_route.setdefault(key, []).append(row)
        shared = {k: v for k, v in by_route.items() if len(v) > 1}
        for key, rows in shared.items():
            for row in rows:
                assert row.note, (
                    f"{row.name} shares {key} with "
                    f"{[r.name for r in rows if r is not row]} and its `note` is "
                    f"empty — a reader cannot tell which of the two a request "
                    f"reaches, and nothing else in the row says"
                )
        assert shared, (
            "no route is shared by two rows, so this guard measured nothing this "
            "run. That is not a failure of the ledger — but if the PUT pair was "
            "split into two routes, delete this guard rather than leave it "
            "reading as coverage it no longer provides."
        )

    def test_every_placeholder_in_a_ledger_path_is_NAMED(self):
        """`{scope}`, never a bare `{}`. The guard normalises the names away, so
        they exist purely for a human — which means nothing but this stops the
        column decaying into `/api/v1/entry/{}/{}`."""
        for row in LEDGER:
            if row.route is None:
                continue
            assert "{}" not in row.route[1], (
                f"{row.name}: the path {row.route[1]!r} carries an unnamed "
                f"placeholder. Name it for the reader; the comparison does not "
                f"care, and that is exactly why nothing else would catch this."
            )


# =============================================================================
# The comparators, on synthetic sets.
# =============================================================================

class TestTheComparators:
    """Every branch of `verb_problems` / `route_problems`, RED with its own sentence
    beside the GREEN matching case — so a green against the real binaries is a
    measurement and not a comparator that agrees with anything."""

    DECLARED = {"alpha": False, "beta": True}

    def test_GREEN_the_matching_verb_table_raises_nothing(self):
        assert verb_problems(self.DECLARED, {"alpha": False, "beta": True}) == []

    def test_RED_an_UNDECLARED_verb(self):
        problems = verb_problems(self.DECLARED, {"alpha": False, "beta": True, "gamma": False})
        assert len(problems) == 1 and "UNDECLARED verb(s) ['gamma']" in problems[0]

    def test_RED_a_STALE_row(self):
        problems = verb_problems(self.DECLARED, {"alpha": False})
        assert len(problems) == 1 and "STALE row(s) for verb(s) ['beta']" in problems[0]

    def test_RED_a_flipped_write_flag(self):
        problems = verb_problems(self.DECLARED, {"alpha": True, "beta": True})
        assert len(problems) == 1 and "['alpha'] disagree" in problems[0]

    def test_GREEN_and_RED_routes(self):
        declared = frozenset({"GET x", "HEAD x"})
        assert route_problems(declared, {"GET x", "HEAD x"}) == []
        grown = route_problems(declared, {"GET x", "HEAD x", "PUT y"})
        assert len(grown) == 1 and "UNDECLARED route(s) ['PUT y']" in grown[0]
        shrunk = route_problems(declared, {"GET x"})
        assert len(shrunk) == 1 and "STALE route(s) ['HEAD x']" in shrunk[0]

    def test_the_verbs_table_parser_reads_rows_and_refuses_garbage(self):
        assert parse_verbs_table(["alpha reads", "beta writes"]) == {"alpha": False, "beta": True}
        with pytest.raises(AssertionError, match="unparseable"):
            parse_verbs_table(["alpha maybe"])

    def test_the_route_projection_expands_GET_and_skips_healthz(self):
        rows = (
            Capability(name="a", effect=READS, cli="a", route=("GET", "/api/v1/alpha/{scope}")),
            Capability(name="b", effect=WRITES, cli="b", route=("PUT", "/api/v1/beta/{x}/{y}")),
            Capability(name="c", effect=READS, cli=None, no_cli_because="probe",
                       route=("GET", "/healthz")),
        )
        assert ledger_route_names(rows) == {"GET alpha", "HEAD alpha", "PUT beta"}
        assert ledger_verbs(rows) == {"a": False, "b": True}


# =============================================================================
# The flake's hand lists, pinned so neither is free text.
# =============================================================================

def _flake_heredoc(name: str) -> list[str]:
    """The lines of one `cat > <name> <<'EOF'` heredoc in `flake.nix`, stripped."""
    text = (REPO / "flake.nix").read_text(encoding="utf-8")
    found = re.findall(
        rf"cat > {re.escape(name)} <<'EOF'\n(.*?)^\s*EOF$", text,
        re.DOTALL | re.MULTILINE,
    )
    assert len(found) == 1, (
        f"expected exactly one `{name}` heredoc in flake.nix, found {len(found)} — "
        f"the check moved or was renamed, and this pin would otherwise compare nothing"
    )
    return [ln.strip() for ln in found[0].splitlines() if ln.strip()]


class TestTheFlakeListsAreTheLedger:
    """`checks.go-client-declares-its-verbs` and `checks.go-server-declares-its-routes`
    diff each binary's output against a heredoc. Pinned here against the ledger, so a
    verb or a route cannot be added in the flake alone (or the ledger alone) without a
    red test — and the binaries themselves are compared against the same ledger by
    `tests/test_go_client_ledgers.py`."""

    def test_the_flake_verb_list_IS_the_ledgers_verbs(self):
        listed = _flake_heredoc("want-all-verbs.txt")
        assert listed == sorted(listed), "the heredoc must stay sorted: the check diffs it as-is"
        assert parse_verbs_table(listed) == ledger_verbs()

    def test_the_flake_route_list_IS_the_ledgers_routes(self):
        listed = _flake_heredoc("want-all.txt")
        assert listed == sorted(listed), "the heredoc must stay sorted: the check diffs it as-is"
        assert set(listed) == ledger_route_names()

    def test_the_ledger_is_not_vacuous(self):
        """The positive control on both projections, spelled by hand: a truncated ledger
        would otherwise agree with an equally truncated heredoc."""
        assert len(ledger_verbs()) == 28  # +refs, +parse, +fold (#326), +hostid (#333), +arc-memberships
        assert len(ledger_route_names()) == 21  # +GET/HEAD memberships
