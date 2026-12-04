"""What a Deployment of the pod assumes, pinned where it now lives — and the flake readers.

🔴 THIS IS THE LIVE HALF OF A SPLIT FILE. `tests/test_flake_image_matches_dockerfile.py` was
two guards in one module: one pinned the retired PYTHON pod image (`packages.server-image`)
against `server/Dockerfile`, two statements of one runtime contract; the other pinned
`cmd/cairn-server/main.go`'s DEFAULTS against what a Deployment assumes — which is the GO pod,
the deployed one. When the Python pod was retired the first guard's premise died with it and
the second's did not, so the file was SPLIT rather than deleted (`AGENTS.md` said so in
advance). What is here:

  * `STORE_DEFAULTS` and the code-default pin: with no environment at all the server must
    resolve the store root, port and token path a Deployment assumes, because the image no
    longer states them (`flake.nix`'s `serverEnv` comment says why it stopped);
  * the image-env absence rule: `serverEnv` may set NO variable the rename resolver reads, in
    either spelling;
  * the non-root uid, owned as a VALUE;
  * and the flake READERS (`flake_attrset`, `flake_int`, `flake_image_block`,
    `flake_image_arg`, `flake_cmd_script`) the two image-contract modules import, with their
    controls. One reader, one place: a second copy drifts from the first and then certifies the
    drift.

🔴 THIS TEST PARSES TWO FILE FORMATS, WHICH MAKES BOTH FORMATS A DEPENDENCY IT DID NOT
OTHERWISE HAVE. A parser that quietly matches nothing reports perfect agreement — an empty set
equals an empty set — so every extraction is paired with a positive control asserting it found
something, and a negative one over realistic near-misses.
"""
from __future__ import annotations

import re
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
FLAKE = ROOT / "flake.nix"
GO_SERVER = ROOT / "cmd" / "cairn-server" / "main.go"

sys.path.insert(0, str(ROOT / "tests"))

from testlib import envalias_go  # noqa: E402

#: The runtime contract a Deployment relies on: where the store is, which port the pod binds,
#: where the bearer token is read from.
#:
#: 🔴 PINNED AGAINST THE CODE DEFAULTS BECAUSE THE IMAGE DOES NOT STATE IT. The images used to
#: set `SUBSYSTEM_STORE_ROOT=/data`, `SUBSYSTEM_STORE_PORT=8102` and
#: `SUBSYSTEM_STORE_TOKEN_FILE=/run/secrets/subsystem-store/token` in their `ENV`; every one of
#: those values was byte-identical to the server's own default, so they configured nothing
#: while costing three deprecation warnings at every pod start. They are gone, so `docker
#: inspect` no longer documents the contract — and the contract is pinned HERE instead.
#:
#: 🔴 SPELLED OUT BY HAND, NEVER DERIVED FROM THE IMPLEMENTATION. A value computed from
#: `main.go` and compared to `main.go` is an identity. These literals are what a manifest in a
#: cluster assumes, so changing a default is a red test here — the notification an operator
#: with a live Deployment needs.
STORE_DEFAULTS = {
    "store": "/data",
    "port": "8102",
    "token_file": "/run/secrets/subsystem-store/token",
}


def go_store_defaults(text: str) -> dict[str, str]:
    """`defaultStore`/`defaultPort`/`defaultTokenFile` out of `cmd/cairn-server/main.go`.

    Keys absent from the result mean the constant did not parse, which the callers branch on —
    a partial parse must not read as partial agreement.
    """
    out: dict[str, str] = {}
    for key, name in (
        ("store", "defaultStore"),
        ("token_file", "defaultTokenFile"),
    ):
        m = re.search(rf'^\s*{name}\s*=\s*"([^"]*)"\s*$', text, re.M)
        if m:
            out[key] = m.group(1)
    m = re.search(r"^\s*defaultPort\s*=\s*(\d+)\s*$", text, re.M)
    if m:
        out["port"] = m.group(1)
    return out


# ---------------------------------------------------------------------------
# The flake readers. Pure functions of text so the controls below can drive the SAME code
# over hostile input — a control that re-implements the parser it is validating certifies
# nothing about the parser that ships.
# ---------------------------------------------------------------------------

def flake_attrset(text: str, name: str) -> dict[str, str] | None:
    """A top-level `name = { K = "V"; … };` attribute set -> a dict.

    Returns None when the binding is absent and `{}` when it is present and EMPTY — two
    different facts (`serverEnv = { };` is today's real value) that a bare dict would collapse.
    """
    m = re.search(rf"^\s*{re.escape(name)}\s*=\s*\{{(.*?)\}}\s*;", text, re.M | re.S)
    if not m:
        return None
    return dict(re.findall(r'(\w+)\s*=\s*"([^"]*)"\s*;', m.group(1)))


def flake_int(text: str, name: str) -> str | None:
    m = re.search(rf"^\s*{re.escape(name)}\s*=\s*(\d+)\s*;", text, re.M)
    return m.group(1) if m else None


def flake_image_block(text: str, maker: str) -> str | None:
    """The `buildLayeredImage { … }` argument set of ONE maker, brace-matched.

    🔴 `maker` IS REQUIRED — THERE IS MORE THAN ONE IMAGE. `flake.nix` builds the pod
    (`mkGoServerImage`) and the browser surface (`mkGoUIImage`), so an unscoped
    `text.find("buildLayeredImage")` returns whichever appears FIRST in the file and every
    assertion below it becomes a claim about source ORDER. The search therefore starts at the
    maker's own binding, and `test_the_readers_are_SCOPED_to_one_maker` pins that two makers
    resolve to DIFFERENT blocks.

    🔴 THE SCOPE IS THE POINT, AND MATCHING LINE-ANYWHERE WAS NOT ENOUGH. Two guards on the
    retired Python image were defeated by a binding of the right NAME in the wrong PLACE (a
    decoy `contents` in the maker's `let`; then the real binding moved there with NO argument
    passed, and the built image did not start). Reading the argument block makes both
    spellings unrepresentable, and removes the false reds line-matching produced on ordinary
    reformatting.
    """
    start = re.search(rf"^\s*{re.escape(maker)}\s*=\s*pkgs:", text, re.M)
    if start is None:
        return None
    i = text.find("buildLayeredImage", start.end())
    if i == -1:
        return None
    try:
        j = text.index("{", i)
    except ValueError:
        return None
    depth = 0
    for k in range(j, len(text)):
        if text[k] == "{":
            depth += 1
        elif text[k] == "}":
            depth -= 1
            if depth == 0:
                return text[j:k + 1]
    return None


def flake_image_arg(text: str, name: str, maker: str) -> str | None:
    """One `name = <value>;` argument from inside ONE maker's image block.

    🔴 THE VALUE ENDS AT A `;` OUTSIDE ANY BRACKET, NOT AT THE FIRST `;` THAT ENDS A LINE. The
    line-ending version TRUNCATES a multi-line attrset value at its first inner `;`, and a
    truncated value is not a parse failure — it returns a non-empty string, so "the argument
    was found" passes and every assertion about a later key then fails naming a cause the tree
    does not have. Depth-counting over the three bracket kinds is enough because `flake.nix`
    has no `;` inside a nix STRING in these blocks; the alternative is a nix parser.
    """
    block = flake_image_block(text, maker)
    if block is None:
        return None
    m = re.search(rf"^\s*{re.escape(name)}\s*=\s*", block, re.M)
    if m is None:
        return None
    depth = 0
    for k in range(m.end(), len(block)):
        c = block[k]
        if c in "([{":
            depth += 1
        elif c in ")]}":
            if depth == 0:
                # The enclosing block closed before the value did: a malformed argument,
                # reported as absent rather than as a prefix of something else.
                return None
            depth -= 1
        elif c == ";" and depth == 0:
            return block[m.end():k].strip()
    return None


def flake_cmd_script(text: str, maker: str) -> str | None:
    """The `.py` script one maker's image `Cmd` runs, or None. Scoped to the maker for the
    reason `flake_image_block` gives; the pod's image runs a binary, so None is its answer."""
    block = flake_image_block(text, maker)
    if block is None:
        return None
    m = re.search(r"Cmd\s*=\s*\[(.*?)\];", block, re.S)
    if not m:
        return None
    scripts = [s for s in re.findall(r'"([^"]*)"', m.group(1)) if s.endswith(".py")]
    return scripts[-1] if scripts else None


@pytest.fixture(scope="module")
def flake() -> str:
    return FLAKE.read_text(encoding="utf-8")


class TestTheReadersSeeSomething:
    """🔴 A ZERO HERE IS INDISTINGUISHABLE FROM AGREEMENT. Read these first."""

    def test_the_code_default_parse_finds_all_three(self):
        """The positive control for the contract's operand: a regex that matched nothing would
        make the pin below compare `{}` against a partial literal and read as a failure about
        the wrong thing — or, with a partial literal, as agreement."""
        found = go_store_defaults(GO_SERVER.read_text(encoding="utf-8"))
        assert set(found) == set(STORE_DEFAULTS), (
            f"the default-constant parse over cmd/cairn-server/main.go found {sorted(found)}, "
            f"not {sorted(STORE_DEFAULTS)} — the constant was renamed or the pattern is wrong"
        )

    def test_the_code_default_parse_can_fail(self):
        """The negative half, on realistic near-misses rather than on empty text."""
        assert go_store_defaults('\tdefaultStoreRoot = "/data"\n') == {}
        assert go_store_defaults("\tdefaultPort = basePort + 2\n") == {}
        assert go_store_defaults(
            '\tdefaultTokenFile = "/run/secrets/subsystem-store/token"\n'
        ) == {"token_file": "/run/secrets/subsystem-store/token"}

    def test_the_scalar_and_attrset_parses_are_not_empty(self, flake):
        assert flake_int(flake, "serverUid") is not None, "no serverUid parsed"
        assert flake_int(flake, "serverPort") is not None, "no serverPort parsed"
        assert flake_attrset(flake, "serverEnv") is not None, (
            "no `serverEnv` attrset parsed — it moved or was renamed, and the absence rule "
            "below would be a claim about nothing"
        )

    def test_the_controls_can_fail(self):
        assert flake_attrset("{ other = { A = \"b\"; }; }", "serverEnv") is None
        assert flake_attrset("  serverEnv = { };\n", "serverEnv") == {}
        assert flake_attrset('  serverEnv = {\n    A = "b";\n  };\n', "serverEnv") == {"A": "b"}
        assert flake_int("{ serverUid = \"not-a-number\"; }", "serverUid") is None
        # 🔴 THE MAKER BINDING IS PRESENT IN THIS FIXTURE ON PURPOSE: without it the reader
        # returns None because it cannot find the SCOPE, a different reason from "the Cmd
        # names no `.py`".
        assert flake_cmd_script(
            '  mkFixtureImage = pkgs:\n    buildLayeredImage {\n'
            '      Cmd = [ "/bin/server" ];\n    };\n', "mkFixtureImage"
        ) is None

    def test_an_arguments_value_is_captured_WHOLE_not_truncated(self):
        """🔴 A TRUNCATED VALUE IS NOT A PARSE FAILURE, WHICH IS WHY IT NEEDS ITS OWN CONTROL.
        Driven over the shipped reader with the shape that broke it: a multi-line override set
        with a `;` at the end of an inner line."""
        fixture = (
            "  mkFixtureImage = pkgs:\n"
            "    buildLayeredImage {\n"
            "      Env = mapAttrsToList f (base // {\n"
            "        FIRST = a;\n"
            "        LAST = b;\n"
            "      });\n"
            "      after = 1;\n"
            "    };\n"
        )
        got = flake_image_arg(fixture, "Env", "mkFixtureImage")
        assert got is not None, "the fixture's Env argument did not parse at all"
        assert "LAST" in got, f"the value was truncated to {got!r}"
        assert "after" not in got, f"the value ran past its own `;`: {got!r}"

    def test_the_readers_are_SCOPED_to_one_maker(self, flake):
        """Two images live in `flake.nix`; an unscoped read picks by ORDER. Three claims: both
        blocks parse, they are DIFFERENT, and an unknown maker yields None rather than a block
        belonging to somebody else."""
        pod = flake_image_block(flake, "mkGoServerImage")
        ui = flake_image_block(flake, "mkGoUIImage")
        assert pod, "no buildLayeredImage block found for `mkGoServerImage`"
        assert ui, "no buildLayeredImage block found for `mkGoUIImage`"
        assert pod != ui, "both makers resolved to the SAME block — the scoping is not working"
        assert flake_image_block(flake, "mkNoSuchImage") is None


class TestTheDeploymentContract:

    def test_the_server_resolves_the_deployment_contract_with_no_env(self):
        """🔴 WHAT THE IMAGE STOPPED SAYING, PINNED WHERE IT NOW LIVES. With no environment at
        all the pod must resolve the three values a live Deployment assumes. Measured on the
        artefact when the image env was dropped: `env -i … cairn-server` names
        `/run/secrets/subsystem-store/token` in its token-file refusal.

        ⚠ AN INVARIANT GUARD: no defect ever moved a default; what it refuses is a default
        moving now that no image `ENV` would contradict it. (Until the Python pod was retired it
        also pinned that server's defaults, and the two against each other.)"""
        go = go_store_defaults(GO_SERVER.read_text(encoding="utf-8"))
        assert go == STORE_DEFAULTS, (
            f"cmd/cairn-server/main.go's defaults are {go}, and a Deployment assumes "
            f"{STORE_DEFAULTS}. Neither the image nor any manifest default states these, so "
            f"this constant is the only place the contract is written down."
        )

    def test_no_image_default_configures_the_store_in_EITHER_spelling(self, flake):
        """🔴 THE IMAGE MAY SET NO VARIABLE THE RENAME RESOLVER READS — EITHER SPELLING.

        An image `ENV` is a DEFAULT present in every container whether or not the manifest
        mentions it: a CURRENT-spelling default outranks a Deployment that sets the deprecated
        one (`internal/envalias` resolves new-name-wins), and a DEPRECATED-spelling one emits a
        deprecation warning at every pod start that no manifest can clear.

        🔴 REGRESSION COVERAGE IN BOTH DIRECTIONS, measured when it was written by replaying it
        over `git archive`s of two commits: `0c23e0f` RED (`CAIRN_PORT`, `CAIRN_STORE_ROOT`,
        `CAIRN_TOKEN_FILE` baked in), `e878f4c` RED (the three `SUBSYSTEM_STORE_*` names), HEAD
        green. It read the Python image's `ENV` too while that existed; the pod image's env is
        DERIVED from `serverEnv` (`tests/test_flake_go_image_runtime_contract.py`), so
        `serverEnv` is the one place a name can enter it.

        The rule is stated over the LEDGER, read from `internal/envalias`, so a variable renamed
        later is covered on the day it is added without anybody editing this.
        """
        ledger = envalias_go.ledger()
        banned = {new for new, _old in ledger} | {old for _new, old in ledger}
        assert len(banned) == 2 * len(ledger) > 0, (
            f"the ledger yielded {len(banned)} names from {len(ledger)} pairs — a spelling "
            f"appears in both columns, or the ledger is empty"
        )
        env = flake_attrset(flake, "serverEnv")
        assert env is not None, "no `serverEnv` parsed — see the readers' controls"
        offenders = sorted(set(env) & banned)
        assert not offenders, (
            f"flake.nix's serverEnv sets {offenders}. The image may not configure the store, "
            f"the port or the token path in either spelling; the values are pinned as code "
            f"defaults by `test_the_server_resolves_the_deployment_contract_with_no_env`."
        )

    def test_the_pod_does_not_run_as_root(self, flake):
        """🔴 THE VALUE, NOT AN AGREEMENT. 65532 is the `runAsUser` the PVC's `fsGroup` story
        depends on. Measured on the retired Python image: with `USER 0:0` and `serverUid = 0;`
        the whole suite once stayed green — no test owned the VALUE. That the image's `User`
        DERIVES from `serverUid` is the image-contract modules' (they read the `User`
        argument); this owns the number."""
        uid = flake_int(flake, "serverUid")
        assert uid is not None, "no serverUid parsed"
        assert uid != "0", (
            "the pod image would run as ROOT. It mounts a PVC and a bearer token; the non-root "
            "uid is the containment."
        )
        assert uid == "65532", (
            f"serverUid is {uid!r}, not the 65532 the PVC's fsGroup story depends on. "
            f"Changing it is a deliberate edit here and in every manifest that mounts the PVC."
        )

    def test_the_port_the_image_exposes_is_the_port_the_server_binds(self, flake):
        """`ExposedPorts` derives from `serverPort` (the image-contract modules pin that); this
        pins `serverPort` to the code default, so the image cannot document a port nothing
        listens on."""
        assert flake_int(flake, "serverPort") == STORE_DEFAULTS["port"]
