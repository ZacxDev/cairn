"""`internal/envalias`'s rename ledger, anchor and warning texts, pinned against LITERALS.

🔴 THIS FILE USED TO PIN TWO SPELLINGS AGAINST EACH OTHER. The retired Python client could not
import `internal/`, so it carried a twin, `lib/env_aliases.py`, and this file compared the pair
set, the removal anchor and the rendered warnings across the two. With the twin gone a
cross-language comparison would be `x == x`, so the expectations below are LITERALS — the
only non-derived operand left — and the Go source is read as text by `testlib/envalias_go.py`.

🔴 THE WHOLE STRING, NOT KEYWORDS: when the artifact under test is prose, a guard on words is
walkable by rewording. A cosmetic reword therefore fails this test — that cost is paid on
purpose, for a sentence an operator reads.

⚠ IT READS THE GO SIDE AS TEXT, so it is blind to a Go-side ARGUMENT-ORDER mistake that still
renders well-formed English. `internal/envalias`'s `TestTheRenderedWarningsAreTheWholeSentence`
pins the rendered sentence and closes it (the retired parity harness used to, by diffing two
real clients' stderr).
"""

from __future__ import annotations

import re
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(Path(__file__).resolve().parent))

from testlib import envalias_go  # noqa: E402

#: 🔴 SPELLED BY HAND, NEVER DERIVED: every `(new, old)` pair, in ledger order. A pair added or
#: removed in `internal/envalias` alone is a red test here, which is the notification an
#: operator with a manifest exporting an old name needs.
LEDGER = (
    ("CAIRN_CONFIG", "SUBSYSTEM_STORE_CONFIG"),
    ("CAIRN_FAILURE_WINDOW_S", "SUBSYSTEM_STORE_FAILURE_WINDOW_S"),
    ("CAIRN_LISTEN_HOST", "SUBSYSTEM_STORE_HOST"),
    ("CAIRN_LOCKOUT_S", "SUBSYSTEM_STORE_LOCKOUT_S"),
    ("CAIRN_MAX_FAILURES", "SUBSYSTEM_STORE_MAX_FAILURES"),
    ("CAIRN_OIDC_AUDIENCE", "CAIRN_SUPABASE_AUDIENCE"),
    ("CAIRN_OIDC_ISSUER", "CAIRN_SUPABASE_ISSUER"),
    ("CAIRN_OIDC_JWKS_URL", "CAIRN_SUPABASE_JWKS_URL"),
    ("CAIRN_OIDC_LEEWAY", "CAIRN_SUPABASE_LEEWAY"),
    ("CAIRN_OIDC_MAX_AGE", "CAIRN_SUPABASE_MAX_AGE"),
    ("CAIRN_OIDC_PROVIDER", "CAIRN_SUPABASE_PROVIDER"),
    ("CAIRN_OIDC_REQUIRE_ROLE", "CAIRN_SUPABASE_REQUIRE_ROLE"),
    ("CAIRN_PORT", "SUBSYSTEM_STORE_PORT"),
    ("CAIRN_STORE_ROOT", "SUBSYSTEM_STORE_ROOT"),
    ("CAIRN_TOKEN", "SUBSYSTEM_STORE_TOKEN"),
    ("CAIRN_TOKEN_FILE", "SUBSYSTEM_STORE_TOKEN_FILE"),
    ("CAIRN_TRUSTED_PROXIES", "SUBSYSTEM_STORE_TRUSTED_PROXIES"),
    ("CAIRN_URL", "SUBSYSTEM_STORE_URL"),
)

#: The window's anchor. It read "the Python client (packages.cairn) is retired" until that
#: happened; the aliases were deliberately KEPT working past it, and the anchor moved to the
#: announcement of their removal (`internal/envalias`'s package doc says why and what is next).
ANCHOR = "a release whose CHANGELOG.md entry announces their removal"

ENV_WARNING = (
    "${old} is a deprecated alias for ${new}. Where both are set in the environment, ${new} is "
    "the one that is read. Both are accepted until " + ANCHOR + "."
)
FILE_WARNING = (
    "{old} in {path} is a deprecated alias for {new}. Where both appear in that file, {new} is "
    "the one that is read. Both are accepted until " + ANCHOR + "."
)


@pytest.fixture(scope="module")
def go_source() -> str:
    return envalias_go.source()


class TestTheExtractorIsAnInstrument:
    """🔴 VALIDATE THE INSTRUMENT BEFORE READING ITS VERDICT. A regex that matched NOTHING — a
    renamed constant, a reformatted literal — yields an empty template and an empty ledger, and
    an empty set compares equal to nothing in a way that reads as agreement."""

    def test_it_finds_a_non_empty_ledger(self, go_source: str) -> None:
        assert len(envalias_go.ledger(go_source)) == len(LEDGER) > 0

    def test_it_resolves_the_whole_concatenated_template(self, go_source: str) -> None:
        template = envalias_go.concatenation(go_source, "envWarningFormat")
        assert template.startswith("$%s is a deprecated alias for $%s.")
        assert ANCHOR in template, template

    def test_a_mutated_go_source_moves_the_answer(self, go_source: str) -> None:
        mutated = go_source.replace("is a deprecated alias for", "is an obsolete name for")
        assert mutated != go_source, "the mutation did not apply — the control is inert"
        assert envalias_go.concatenation(mutated, "envWarningFormat") != (
            envalias_go.concatenation(go_source, "envWarningFormat")
        )
        dropped = go_source.replace('{New: "CAIRN_URL", Old: "SUBSYSTEM_STORE_URL"},\n', "")
        assert dropped != go_source, "the mutation did not apply — the control is inert"
        assert len(envalias_go.ledger(dropped)) == len(envalias_go.ledger(go_source)) - 1


class TestTheGoLedgerIsPinned:
    def test_the_pair_list_is_exactly_the_literal(self, go_source: str) -> None:
        """🔴 FAILS WHEN THE SET GROWS *OR* SHRINKS, AND ON ORDER. A pair removed is a deprecated
        name that silently stops resolving for every deployment still exporting it."""
        assert envalias_go.ledger(go_source) == LEDGER

    def test_the_removal_anchor_is_the_literal(self, go_source: str) -> None:
        assert envalias_go.anchor(go_source) == ANCHOR

    def test_every_rendered_env_warning_is_the_whole_sentence(self, go_source: str) -> None:
        for new, old in LEDGER:
            assert envalias_go.env_warning(go_source, new, old) == ENV_WARNING.format(
                old=old, new=new
            )

    def test_every_rendered_file_warning_is_the_whole_sentence(self, go_source: str) -> None:
        path = "/tmp/synthetic/config/env"
        for new, old in LEDGER:
            assert envalias_go.file_warning(go_source, new, old, path) == FILE_WARNING.format(
                old=old, new=new, path=path
            )


def _collisions(ledger, taken: set[str]) -> list[str]:
    """Ledger new-names that are ALREADY live variables meaning something else.

    🔴 A NAMED FUNCTION SO THE NEGATIVE CONTROL BELOW RUNS THE SAME CODE THE GUARD DOES.
    Spelled inline at the guard, the "control" could only ever re-assert facts about its
    own fixture — which is what it did: it built a `taken` set, checked two memberships in
    it, and never executed the loop. Breaking the real predicate to `new in set()` left it
    green. With one implementation, the control's fixture drives the predicate under test,
    so breaking the predicate reddens the control.
    """
    return sorted(new for new, _old in ledger if new in taken)


class TestTheLedgerItself:
    def test_no_new_name_collides_with_a_live_variable(self) -> None:
        """🔴 THE `CAIRN_HOST` COLLISION, PINNED SO IT CANNOT BE RE-INTRODUCED.

        `CAIRN_HOST` is the human-readable machine LABEL — read directly by
        `internal/hostid` and rendered into client output — while
        `SUBSYSTEM_STORE_HOST` is the pod's LISTEN ADDRESS. The mechanical prefix swap
        would have pointed a pod's `bind()` at an operator's machine label AND let a listen
        address hijack the label that lands in rendered output. `CAIRN_LISTEN_HOST` is the
        answer, and this is the guard that keeps a later "tidy-up" from undoing it.

        ⚠ AN INVARIANT GUARD, NOT REGRESSION COVERAGE. The collision was caught while
        choosing the names; no shipped code ever had it.

        🔴 `taken` IS DERIVED, AND THE HAND-WRITTEN SET IT REPLACED WAS ALREADY WRONG.
        It named six strings, one of which — `CAIRN_CACHE_ROOT` — is read by NOTHING
        (`internal/client/readstore.go` says the env override was deliberately not added). A set that is wrong today cannot be trusted to see the
        next collision, which is the whole job.

        🔴 WHY A TREE-WIDE `CAIRN_[A-Z_]+` SWEEP CANNOT ANSWER THIS, stated because it is
        the obvious thing to reach for and it is vacuous: the ledger's OWN new names are
        live too, so "every CAIRN_* in the tree" minus "the ledger" is the ledger's
        complement by construction and the assertion below could never fail. What IS
        non-vacuous is a source that stays true without anybody maintaining it against the
        ledger — a name read DIRECTLY from the environment. The rule is that a renamed
        variable is never read that way (`internal/envalias` owns every one of them), so a
        direct read is, by construction, a name some other subsystem owns.
        """
        # The names OTHER subsystems own, read out of the files that declare them: the client's
        # environment-read constants that do NOT go through `internal/envalias`
        # (`internal/client/envreads.go`, `CAIRN_ROUTES` in `instances.go`) and the host label
        # list (`internal/hostid`). A tree-wide `CAIRN_*` sweep is vacuous here for the reason
        # above. (The retired Python client was swept by direct `os.environ` reads instead.)
        declared = re.compile(r'^\s*[A-Za-z]+Env\w*\s*=\s*"(CAIRN_[A-Z0-9_]+)"', re.M)
        found: set[str] = set(
            declared.findall((REPO / "internal/client/envreads.go").read_text(encoding="utf-8"))
        )
        routes = re.search(r'^\s*RoutesEnv\s*=\s*"(CAIRN_[A-Z0-9_]+)"',
                           (REPO / "internal/client/instances.go").read_text(encoding="utf-8"),
                           re.M)
        assert routes, "internal/client/instances.go declares no RoutesEnv — the reader is broken"
        found.add(routes.group(1))
        label = re.search(r"HostLabelEnv = \[\]string\{([^}]*)\}",
                          (REPO / "internal/hostid/hostid.go").read_text(encoding="utf-8"))
        assert label, "internal/hostid declares no HostLabelEnv list — the reader is broken"
        found.update(re.findall(r'"([A-Z0-9_]+)"', label.group(1)))

        # 🔴 THE POSITIVE CONTROL. A reader that matched nothing would make `found` empty and
        # this guard a claim about an empty intersection.
        assert {"CAIRN_MIRROR_ROOT", "CAIRN_ROUTES", "CAIRN_HOST"} <= found, (
            f"the declared-name reader found {sorted(found)}; it must see CAIRN_MIRROR_ROOT, "
            "CAIRN_ROUTES and CAIRN_HOST, which those files declare — the pattern is wrong"
        )

        offenders = _collisions(envalias_go.ledger(), found)
        assert not offenders, (
            f"{offenders} are already live variables meaning something else; a rename "
            "onto one makes two features read one name"
        )

    def test_the_collision_PREDICATE_can_go_red(self) -> None:
        """🔴 THE NEGATIVE CONTROL FOR THE GUARD ABOVE, WHICH IS OTHERWISE A ZERO.

        Every name in today's ledger passes, so the guard above is a claim about an empty
        intersection — indistinguishable from a `taken` set built by a broken sweep, or
        from a predicate that cannot reject anything.

        🔴 IT RUNS `_collisions`, THE PREDICATE ITSELF, WHICH IS THE WHOLE POINT AND IS
        WHAT THE PREVIOUS VERSION DID NOT DO. That one built a subset of `taken` and
        asserted two membership facts about it; the guard's loop never executed. It was a
        fixture sanity check wearing a negative control's label.

        Measured, one mutation — the collision predicate emptied to `new in set()`, so it
        can never report a collision:

            before the rewrite (inline `assert new not in set()`):  37 passed, 0 failed
            after  the rewrite (`_collisions(…, set())`):            36 passed, 1 failed

        and the one failure is THIS test, on the first `_collisions` assertion below. So
        the mutant was previously SURVIVED by the whole module and is now killed here and
        nowhere else — the attribution the row exists for.

        The hostile ledger is the MECHANICAL PREFIX SWAP — `SUBSYSTEM_STORE_HOST` ->
        `CAIRN_HOST` — which is the actual defect the real ledger avoids, not an invented
        collision. The second assertion is the other direction: the same predicate over
        the same `taken` accepts the spelling the ledger really uses, so a predicate that
        simply reported everything would fail here.
        """
        taken = {"CAIRN_HOST", "ASIB_HOST", "ACTIVITY_HOST"}
        assert "CAIRN_HOST" in taken, (
            f"the fixture is wrong before the predicate is even reached: {sorted(taken)} "
            "does not contain CAIRN_HOST, the machine label this collision is about"
        )

        swapped = [("CAIRN_HOST", "SUBSYSTEM_STORE_HOST")]
        assert _collisions(swapped, taken) == ["CAIRN_HOST"], (
            "the collision predicate accepted the mechanical prefix swap, so the guard "
            "above is not measuring what its docstring claims"
        )

        chosen = [("CAIRN_LISTEN_HOST", "SUBSYSTEM_STORE_HOST")]
        assert _collisions(chosen, taken) == [], (
            "the collision predicate rejects the spelling the ledger actually uses — it "
            "is not discriminating, and the guard above would be red on a correct tree"
        )

    def test_the_verifier_rename_is_present_in_full_and_in_the_middle(self) -> None:
        """🔴 THE SECOND RENAME: PINNED AS A SET, AS A POSITION, AND AS A LEDGER-WIDE BOUND.

        `CAIRN_SUPABASE_*` → `CAIRN_OIDC_*` covers the SEVEN settings of the JWT verifier in
        `internal/identity`. THREE things have to hold and none implies another:

        * **all seven, and no more.** A partial rename is the worst outcome available: six
          settings read from either spelling and the seventh silently stops resolving, so a
          deployment that migrated its manifest comes up with one check off.
        * **sorted into the MIDDLE of the ledger** — after `CAIRN_MAX_FAILURES`, before
          `CAIRN_PORT`. The order is a property of the ledger: warnings are emitted in it,
          and `internal/envalias`'s `TestTheLedgerIsSortedByNewName` pins the sort.
        * **no pair ANYWHERE IN THE LEDGER aliases a GoTrue-specific or RETIRED name.**
          `CAIRN_SUPABASE_REDIRECT_URL` configures the GoTrue PKCE flow and is honestly
          named for what it talks to; `CAIRN_SUPABASE_JWT_SECRET`/`_JWT_SECRET_FILE` are
          RETIRED, and a pair for either would turn a startup refusal into a working alias.
          🔴 THE SWEEP IS OVER `LEDGER`, NOT OVER `want`, AND THE DIFFERENCE IS THE WHOLE
          CLAIM: the hazard is a pair ADDED, under ANY new spelling, and the first bullet
          sees only pairs whose new name starts `CAIRN_OIDC_`. A pair spelled
          `("CAIRN_UI_REDIRECT_URL", "CAIRN_SUPABASE_REDIRECT_URL")` is invisible to the
          first bullet and is exactly the hazard.

        ⚠ REGRESSION coverage: at `d7e1fec` none of these pairs exists, so the expected set
        is absent from the ledger and this is RED there — measured, together with the three
        probes recorded in `internal/identity/oidcrename_test.go`.

        🔴 THE THIRD BULLET'S LOOP USED TO ITERATE `want` — THE LITERAL DEFINED IN THIS
        FUNCTION — WHICH MADE IT A PROPERTY OF A CONSTANT AND UNABLE TO GO RED ON ANY TREE.
        `got == want` is already an exact-literal comparison above it, so the loop restated
        what that line had settled. Measured rather than reasoned, and the measurement is
        the reason the sweep is over `LEDGER` now: injecting the two pairs named above into
        `LEDGER` left the old loop GREEN, while the same assertion over `LEDGER` goes RED
        naming the offending old spelling. ⚠ A mutant whose NEW name starts `CAIRN_OIDC_`
        does NOT exercise this bullet — `got == want` kills it first — so it is the wrong
        mutant to prove this guard with, in either direction.
        """
        want = (
            ("CAIRN_OIDC_AUDIENCE", "CAIRN_SUPABASE_AUDIENCE"),
            ("CAIRN_OIDC_ISSUER", "CAIRN_SUPABASE_ISSUER"),
            ("CAIRN_OIDC_JWKS_URL", "CAIRN_SUPABASE_JWKS_URL"),
            ("CAIRN_OIDC_LEEWAY", "CAIRN_SUPABASE_LEEWAY"),
            ("CAIRN_OIDC_MAX_AGE", "CAIRN_SUPABASE_MAX_AGE"),
            ("CAIRN_OIDC_PROVIDER", "CAIRN_SUPABASE_PROVIDER"),
            ("CAIRN_OIDC_REQUIRE_ROLE", "CAIRN_SUPABASE_REQUIRE_ROLE"),
        )
        got = tuple(p for p in envalias_go.ledger() if p[0].startswith("CAIRN_OIDC_"))
        assert got == want, (
            f"the verifier rename is {got}, want {want}. A pair missing here is a deprecated "
            "spelling that silently stopped resolving for one setting while six still work"
        )

        names = [new for new, _old in envalias_go.ledger()]
        first, last = names.index(want[0][0]), names.index(want[-1][0])
        assert names[first - 1] == "CAIRN_MAX_FAILURES", names
        assert names[last + 1] == "CAIRN_PORT", names

        # Over the WHOLE ledger, not over `want`: see the third bullet. A pair added under
        # any new spelling is the hazard, and `want` cannot see one.
        for _new, old in envalias_go.ledger():
            assert not old.startswith(
                ("CAIRN_SUPABASE_REDIRECT", "CAIRN_SUPABASE_JWT_SECRET")
            ), f"{old} is a GoTrue-specific or RETIRED name and must not be aliased"

    def test_the_removal_anchor_carries_no_date(self) -> None:
        """The window is anchored to a MILESTONE a reader can check, never to a date.

        `CHANGELOG.md` states the rule for the repository — *"a date says when somebody
        looked; a sha says which tree they looked at"* — and `tests/leakscan.py`'s
        `_DATED_STAMP` rule would refuse the commit besides. There is no semver here to
        hang a version on: `flake.nix` sets `version = self.shortRev`.
        """
        assert not re.search(r"\b(19|20)\d\d\b", envalias_go.anchor())
        assert "CHANGELOG.md" in envalias_go.anchor()
