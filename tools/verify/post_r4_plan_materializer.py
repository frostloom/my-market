#!/usr/bin/env python3
"""Offline post-R4 Markdown plan binder; stdlib only, never runs plan commands.

Input is a UTF-8 Markdown subplan with a real PLAN STATUS field and exactly one
```post-r4-plan JSON ledger, format post-r4-plan/v1. Its schema_files, proto_files,
versions, tasks and review_focus bind the obligations in post-r4-plan-template.md.
Tasks use the existing platform_plan_docs ledger/test-symbol grammar. review_focus
adds command, exactly the owner's GREEN Run. No guessed provenance is accepted:
manifest_path/SHA, r4_base_sha and full baseline hashes are read/computed here.

The normative Task 7 document is a specification, not a filled subplan. Passing
that document alone fails closed for missing bindings. This module does not fill
placeholders, select versions, authorize implementation, or install dependencies.
"""
import argparse
import copy
import hashlib
import json
from pathlib import Path
import re
import shlex
import subprocess
import sys

try:
    from tools.verify import platform_plan_docs as gate
except ModuleNotFoundError:  # Direct script invocation from any working directory.
    import platform_plan_docs as gate


FORMAT = "post-r4-plan/v1"
OWNERSHIP_COLUMNS = ("focus_case", "task", "exact_test_path", "exact_test_name", "command")
PROVENANCE_KEYS = ("manifest_path", "manifest_sha256", "r4_base_sha", "r4_owned_digest")
STATUS = re.compile(r"^[ \t]*>?[ \t]*(?:\*\*)?(?:PLAN STATUS|STATUS|状态)[ \t]*[:：][ \t]*(.+?)[ \t]*$", re.I | re.M)


def checksum(raw):
    return hashlib.sha256(raw).hexdigest()


def _fail(errors):
    if errors:
        raise ValueError("\n".join(errors))


def _regular_path(value, label, directory=False, must_exist=True):
    path = Path(value).absolute()
    if any(part.is_symlink() for part in (path, *path.parents)):
        raise ValueError(f"{label}: symlink path forbidden: {path}")
    if must_exist and not (path.is_dir() if directory else path.is_file()):
        raise ValueError(f"{label}: real {'directory' if directory else 'file'} missing: {path}")
    return path


def _git(repo, *args):
    try:
        result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True)
    except OSError as exc:
        raise ValueError(f"git preflight unavailable: {exc}") from exc
    if result.returncode:
        raise ValueError(f"git preflight failed: {' '.join(args)} (exit {result.returncode})")
    return result.stdout


def _visible_markdown(text):
    """Hide prose comments only, never comment-like tokens in fenced JSON strings."""
    lines = text.splitlines(keepends=True)
    protected = {n for n, _, lang in gate._lines(text) if lang is not None}
    prose = "".join("\n" if n in protected else line for n, line in enumerate(lines, 1))
    visible = re.sub(r"<!--[\s\S]*?-->", lambda m: "\n" * m.group().count("\n"), prose)
    visible_lines = visible.splitlines(keepends=True)
    return "".join(line if n in protected else visible_lines[n - 1]
                   for n, line in enumerate(lines, 1))


def _block_span(path, text, language):
    visible = _visible_markdown(text)
    lines = visible.splitlines(keepends=True)
    spans, fence, start, active = [], None, None, False
    for index, line in enumerate(lines):
        match = gate.FENCE.match(line.rstrip("\r\n"))
        if not match:
            continue
        if fence is None:
            fence = match.group(1)
            start = index
            active = match.group(2).strip() == language
        elif (match.group(1)[0] == fence[0] and len(match.group(1)) >= len(fence)
              and not match.group(2).strip()):
            if active:
                spans.append((start, index))
            fence, active = None, False
    if active:
        raise ValueError(f"{path}: unterminated {language} binding block")
    if len(spans) != 1:
        raise ValueError(f"{path}: requires exactly one {language} binding block")
    return spans[0], lines


def read_block(path, text, language):
    """Parse exactly one active fenced JSON block, preserving quoted data."""
    (start, end), lines = _block_span(path, text, language)
    node, errors = gate._review_json(path, "".join(lines[start + 1:end]))
    _fail(errors)
    return node


def _statuses(text):
    visible = _visible_markdown(text)
    return [match.group(1).strip().strip("*").strip()
            for _, line, lang in gate._lines(visible) if lang is None
            for match in [STATUS.match(line)] if match]


def placeholder_errors(path, text):
    """Scan *all* prose/comments and structured strings with local grammar exceptions."""
    errors = []
    structured = {"post-r4-plan", "post-r4-provenance"}
    for number, line, language in gate._lines(text):
        if language in structured:
            continue  # Parsed recursively below, preserving signature/Run context.
        context = "command" if line.startswith("| ") or line.startswith("Run: ") else None
        if gate._has_plan_placeholder(line, context) or re.search(r"占位(?:值|路径|符)|待绑定|待填写", line):
            errors.append(f"{path}:{number}: placeholder remains")
    for language in structured:
        if any(lang == language for _, _, lang in gate._lines(text)):
            node = read_block(path, text, language)
            def scan(value, context=None):
                if isinstance(value, str):
                    if gate._has_plan_placeholder(value, context) or re.search(r"占位(?:值|路径|符)|待绑定|待填写", value):
                        errors.append(f"{path}: placeholder remains in {context}: {value}")
                elif isinstance(value, dict):
                    for key, child in value.items():
                        scan(key); scan(child, key)
                elif isinstance(value, list):
                    for child in value:
                        scan(child, context)
            # The embedded freeze manifest is provenance, not a binding: its
            # known_limits and rollback_entrypoints quote real commands, and a
            # rollback like `seckillctl end -activity=<id>` uses a metavariable
            # because the id is supplied at run time. Scanning it here would
            # reject an honest freeze. Its own schema and census already gate it.
            scan({key: value for key, value in node.items() if key != "freeze_manifest"})
    return errors


def template_status_errors(path, text, plan=None):
    """Explicit template status permits deferred bindings, never executable work."""
    statuses = _statuses(text)
    if len(statuses) != 1 or not statuses[0].startswith("POST-R4 TEMPLATE"):
        return [f"{path}: requires one PLAN STATUS: POST-R4 TEMPLATE field"]
    errors = []
    def scan(value):
        if isinstance(value, dict):
            if value.get("executable") not in (None, False) or value.get("status") in ("EXECUTABLE", "EXECUTING", "DONE"):
                errors.append(f"{path}: POST-R4 TEMPLATE product work marked executable")
            for child in value.values():
                scan(child)
        elif isinstance(value, list):
            for child in value:
                scan(child)
    scan(plan)
    outside = "\n".join(line for _, line, lang in gate._lines(text) if lang is None)
    if re.search(r"^\s*[-*]\s+\[[xX]\]", outside, re.M) or re.search(r"^\s*(?:executable\s*[:=]\s*true|product\s+work\s*[:=]\s*EXECUTABLE)\b", outside, re.I | re.M):
        errors.append(f"{path}: POST-R4 TEMPLATE product work marked executable")
    return errors


def _go_has_bypass_flags(tokens):
    """Lex flag positions, not substrings or flag-value contents; never interpret shell."""
    index = 0
    while index < len(tokens):
        name, separator, _ = tokens[index].partition("=")
        if name in ("-list", "--list", "-exec", "--exec", "-skip", "--skip"):
            return True
        if not separator and name in ("-run", "--run", "-count", "--count", "-timeout", "--timeout", "-tags", "--tags"):
            index += 1  # The following token is a value, even if it starts '-'.
        index += 1
    return False


def _real_test_command(command, test):
    """Conservative selector grammar, not shell execution or a compiler proof."""
    if not isinstance(command, str):
        return False
    try:
        lexer = shlex.shlex(command, posix=True, punctuation_chars=";&|")
        lexer.whitespace_split = True
        lexer.commenters = "#"
        tokens = list(lexer)
    except ValueError:
        return False
    # Binding is deliberately a single test invocation. cwd can be supplied by
    # `cd exact/path &&` but echo/printf/pipelines cannot lend flags to a test.
    if len(tokens) >= 3 and tokens[0] == "cd" and tokens[2] == "&&":
        tokens = tokens[3:]
    goflags_assignments = []
    while tokens and (tokens[0] in ("env", "time") or re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*=[^\n]*", tokens[0])
                      or tokens[0].startswith("GOFLAGS:")):
        assignment = re.match(r"^GOFLAGS[=:](.*)$", tokens[0])
        if assignment:
            try:
                goflags_assignments.append(shlex.split(assignment.group(1)))
            except ValueError:
                return False
        tokens = tokens[1:]
    if not tokens or any(token in (";", "&", "|", "&&", "||") for token in tokens):
        return False
    name = f"{test.get('class')}.{test.get('method')}"
    executable = Path(tokens[0]).name
    if test.get("parent_function"):
        # Selector discovery alone does not prove execution/failure propagation.
        # After optional cwd/env/time prefixes, the sole command must be go test;
        # no conditional skip, fallback, pipeline or later status-masking segment.
        # Keep assignment boundaries: only the last value is effective, but any
        # earlier banned value also makes an owning command ambiguous and unsafe.
        effective_goflags = goflags_assignments[-1] if goflags_assignments else []
        if any(_go_has_bypass_flags(value) for value in goflags_assignments[:-1]):
            return False
        if _go_has_bypass_flags(effective_goflags) or _go_has_bypass_flags(tokens[2:]):
            return False
        # Prefix assignments were inspected above; selector discovery needs only
        # the sole normalized invocation (including conservative GOFLAGS: input).
        invocation = " ".join(shlex.quote(token) for token in tokens)
        return tokens[:2] == ["go", "test"] and gate._go_run_selector(invocation) == test.get("method")
    if executable in ("gradlew", "gradle") and "test" in tokens:
        selectors = [tokens[i + 1] for i, token in enumerate(tokens[:-1]) if token == "--tests"]
        return selectors == [name]
    if executable in ("pytest", "vitest", "jest"):
        selectors = [tokens[i + 1] for i, token in enumerate(tokens[:-1]) if token in ("-k", "-t", "--testNamePattern")]
        return len(selectors) == 1 and selectors[0] in (name, test.get("method"))
    return executable in ("python", "python3") and tokens[1:3] == ["-m", "unittest"] and name in tokens[3:]


def _review_prose_errors(path, text, plan):
    """Source Review Focus tables must exactly mirror five-column owning rows."""
    expected = {(row["focus_case"], row["task"]): row for row in ownership_rows(plan)}
    inside, headers, errors, focus_level = False, None, [], None
    for _, line, lang in gate._lines(_visible_markdown(text)):
        if lang is not None:
            continue
        heading = gate.HEADING.match(line)
        if heading:
            level = len(heading.group(1))
            if inside and level <= focus_level:
                inside = False
            if not inside and heading.group(2) == "Review Focus":
                inside, focus_level = True, level
            headers = None
        if not inside:
            continue
        cells = gate._cells(line)
        if cells is None:
            headers = None
            continue
        if headers is None:
            headers = cells
            if headers != list(OWNERSHIP_COLUMNS):
                errors.append(f"{path}: Review Focus source table requires exactly: {' | '.join(OWNERSHIP_COLUMNS)}")
            continue
        if gate._separator(cells):
            continue
        if headers != list(OWNERSHIP_COLUMNS) or len(cells) != len(headers) or not all(cells):
            errors.append(f"{path}: Review Focus prose row lacks exact owner/test/command columns")
            continue
        actual = dict(zip(OWNERSHIP_COLUMNS, cells))
        owned = expected.get((actual["focus_case"], actual["task"]))
        # Markdown escapes belong to the representation, not the command value.
        encoded = {key: value.replace("\\", "\\\\").replace("|", "\\|") for key, value in owned.items()} if owned else None
        if actual != encoded:
            errors.append(f"{path}: Review Focus source row contradicts exact owner path/name/command: {actual['focus_case']}")
    return errors


def ownership_rows(plan):
    """Fail closed on ambiguous owners, selectors and commands; return schema rows."""
    errors, rows, seen = [], [], set()
    tasks = {task.get("id"): task for task in plan.get("tasks", [])
             if isinstance(task, dict) and isinstance(task.get("id"), str)}
    reviews = plan.get("review_focus")
    if not isinstance(reviews, list) or not reviews:
        raise ValueError("Review Focus requires owner/test/command rows")
    for review in reviews:
        if not isinstance(review, dict):
            errors.append("Review Focus row requires owner/test/command"); continue
        for key in ("case", "owner", "test", "command"):
            if not isinstance(review.get(key), str) or not review[key].strip():
                errors.append(f"Review Focus requires nonempty {key}")
        case, owner = review.get("case"), review.get("owner")
        if not isinstance(case, str) or not isinstance(owner, str):
            continue
        if case in seen:
            errors.append(f"Review Focus duplicate focus_case: {case}")
        seen.add(case)
        task = tasks.get(owner)
        if task is None:
            errors.append(f"Review Focus owner must bind existing task: {owner}"); continue
        test = task.get("test")
        if not isinstance(test, dict):
            errors.append("Review Focus owner lacks exact test"); continue
        name = f"{test.get('class')}.{test.get('method')}"
        if review.get("test") != name:
            errors.append(f"Review Focus test does not match owner {owner}: {name}")
        greens = [step.get("Run") for step in task.get("steps", [])
                  if isinstance(step, dict) and step.get("phase") == "GREEN"]
        if len(greens) != 1 or not isinstance(greens[0], str) or review.get("command") != greens[0]:
            errors.append(f"Review Focus command must equal unique owner GREEN Run: {owner}")
        if not _real_test_command(review.get("command"), test):
            errors.append(f"Review Focus requires real exact test command: {owner}")
        row = dict(zip(OWNERSHIP_COLUMNS, (case, owner, test.get("path"), name, review.get("command"))))
        if any(not isinstance(value, str) or not value.strip() or any(c in value for c in "\r\n\x00") for value in row.values()):
            errors.append(f"Review Focus row requires single-line exact values: {owner}")
        rows.append(row)
    _fail(errors)
    return rows


def aggregate_command(rows):
    """Order-preserving deduplication; && preserves failure and per-command cwd."""
    commands = dict.fromkeys(row["command"] for row in rows)
    # A trailing shell comment would swallow ')' and subsequent && commands.
    if any("#" in command for command in commands):
        return " && ".join(f"(\n{command}\n)" for command in commands)
    return " && ".join(f"({command})" for command in commands)


def _aggregate_section(rows):
    command = aggregate_command(rows)
    if "\n" in command or "`" in command:
        return "## Aggregate Verification\n\nRun:\n```sh\n" + command + "\n```"
    return "## Aggregate Verification\n\nRun: `" + command + "`"


def _table(rows):
    def cell(value):
        return value.replace("\\", "\\\\").replace("|", "\\|")
    return ("| " + " | ".join(OWNERSHIP_COLUMNS) + " |\n| " + " | ".join("---" for _ in OWNERSHIP_COLUMNS) + " |\n" +
            "\n".join("| " + " | ".join(cell(row[key]) for key in OWNERSHIP_COLUMNS) + " |" for row in rows))


def _binding_structure_errors(path, plan):
    """Offline requirements; filesystem/Git proof stays in the local preflight."""
    errors = []
    tasks = plan.get("tasks")
    if not isinstance(tasks, list) or not tasks:
        return [f"{path}: tasks require bindings"]
    for task in tasks:
        if not isinstance(task, dict):
            errors.append(f"{path}: task must be object"); continue
        for key in ("files", "fixtures", "prerequisites", "signatures"):
            if not isinstance(task.get(key), list) or not task[key]:
                errors.append(f"{path}: {key} require nonempty bindings")
        if not isinstance(task.get("cleanup"), str) or not task["cleanup"].strip():
            errors.append(f"{path}: cleanup requires command")
        test = task.get("test")
        if not isinstance(test, dict) or any(not isinstance(test.get(k), str) or not test[k].strip() for k in ("path", "class", "method")):
            errors.append(f"{path}: test requires exact path/class/method"); continue
        steps = task.get("steps")
        if not isinstance(steps, list):
            errors.append(f"{path}: RED/GREEN steps require Run"); continue
        for phase in ("RED", "GREEN"):
            selected = [s for s in steps if isinstance(s, dict) and s.get("phase") == phase]
            if len(selected) != 1:
                errors.append(f"{path}: exactly one {phase} with Run required")
            elif not _real_test_command(selected[0].get("Run"), test) or not selected[0].get("expected"):
                errors.append(f"{path}: {phase} requires exact test Run and expected result")
    return errors


def bound_markdown_errors(path, text):
    """Offline integrity gate: exact rows/aggregate/provenance and no placeholders.

    It does not re-read Git/Manifest. --materialized-plan FILE.md --repo DIR also
    calls validate_materialized_plan to recheck the current checkout before work.
    """
    try:
        errors = placeholder_errors(path, text)
        plan = read_block(path, text, "post-r4-plan")
        provenance = read_block(path, text, "post-r4-provenance")
        errors.extend(_binding_structure_errors(path, plan))
        rows = ownership_rows(plan)
        statuses = _statuses(text)
        if len(statuses) != 1 or not statuses[0].startswith("POST-R4 MATERIALIZED") or plan.get("status") != "POST-R4 MATERIALIZED":
            errors.append(f"{path}: bound plan requires POST-R4 MATERIALIZED status")
        if plan.get("format") != FORMAT:
            errors.append(f"{path}: bound plan requires format {FORMAT}")
        if any(key not in provenance or provenance[key] != plan.get(key) for key in PROVENANCE_KEYS):
            errors.append(f"{path}: provenance must match bound ledger manifest/base/file hashes")
        if not isinstance(provenance.get("manifest_sha256"), str) or not re.fullmatch(r"[0-9a-f]{64}", provenance["manifest_sha256"]):
            errors.append(f"{path}: provenance requires raw manifest SHA-256")
        if not isinstance(provenance.get("r4_base_sha"), str) or not re.fullmatch(r"[0-9a-f]{40}", provenance["r4_base_sha"]):
            errors.append(f"{path}: provenance requires exact R4 base SHA")
        hashes = provenance.get("r4_owned_digest")
        if not isinstance(hashes, str) or not re.fullmatch(r"[0-9a-f]{64}", hashes):
            errors.append(f"{path}: provenance requires the full R4 census digest")
        if _table(rows) not in text:
            errors.append(f"{path}: Review Focus Ownership table must match exact owner/test/command ledger rows")
        errors.extend(_review_prose_errors(path, text, plan))
        aggregate = _aggregate_section(rows)
        if aggregate not in text:
            errors.append(f"{path}: aggregate verification command must cover every owning test")
        return errors
    except (ValueError, TypeError, KeyError) as exc:
        return [f"{path}: {exc}"]


def materialize(manifest_path, template_paths, output_dir) -> list[Path]:
    """Read Manifest first, preflight ALL inputs, then write only bound Markdown.

    Output must be a new directory or an empty real directory with an existing
    parent, disjoint from inputs and all product paths. Never overwrite evidence.
    """
    manifest_path = _regular_path(manifest_path, "Manifest")
    try:
        raw_manifest = manifest_path.read_bytes()
        manifest, errors = gate._review_json(manifest_path, raw_manifest.decode("utf-8"))
        _fail(errors)
        repo = Path(_git(manifest_path.parent, "rev-parse", "--show-toplevel").decode().strip()).resolve()
        sha = manifest.get("git_sha")
        if not isinstance(sha, str) or not re.fullmatch(r"[0-9a-f]{40}", sha):
            raise ValueError("non-ancestor/invalid r4_base_sha (Manifest.git_sha)")
        try:
            _git(repo, "merge-base", "--is-ancestor", sha, "HEAD")
        except ValueError as exc:
            raise ValueError("non-ancestor/invalid r4_base_sha (Manifest.git_sha)") from exc
        names = _git(repo, "ls-tree", "-r", "-z", sha).decode("utf-8").rstrip("\0").split("\0")
        # The manifest cannot be in the census it defines: re-freezing changes
        # its bytes, so including it would make the next freeze fail against
        # its own previous hash. Exclude the manifest's own path.
        manifest_rel = manifest_path.relative_to(repo).as_posix()
        census = []
        for entry in names:
            if not entry:
                continue
            meta, name = entry.split("\t", 1)
            if name != manifest_rel:
                census.append((name, meta.split()[2]))
        census_digest = checksum(gate._census_listing(census).encode("utf-8"))
        if not template_paths:
            raise ValueError("nonempty template_paths required")
        templates = [_regular_path(p, "template") for p in template_paths]
        if any(p.suffix != ".md" for p in templates):
            raise ValueError("template must be Markdown .md")
        if len({p.name for p in templates}) != len(templates):
            raise ValueError("duplicate output plan name")
        output = _regular_path(output_dir, "output", directory=True, must_exist=False)
        rendered, product_paths = [], []
        for template in templates:
            raw_template = template.read_bytes()
            text = raw_template.decode("utf-8")
            source_text = text
            plan = read_block(template, text, "post-r4-plan")
            _fail(template_status_errors(template, text, plan))
            _fail(placeholder_errors(template, text))
            if plan.get("format") != FORMAT:
                raise ValueError(f"template requires format {FORMAT}")
            if any(key in plan for key in PROVENANCE_KEYS) or any(lang == "post-r4-provenance" for _, _, lang in gate._lines(text)):
                raise ValueError("template must not supply computed provenance")
            if "## Review Focus Ownership" in text or "## Aggregate Verification" in text:
                raise ValueError("template must not supply generated ownership/aggregate sections")
            bound = copy.deepcopy(plan)
            bound.update(manifest_path=manifest_path.relative_to(repo).as_posix(),
                         manifest_sha256=checksum(raw_manifest), r4_base_sha=sha,
                         r4_owned_digest=census_digest, status="POST-R4 MATERIALIZED")
            _fail(gate.validate_materialized_plan(bound, repo))
            _fail(_review_prose_errors(template, text, bound))
            for task in bound["tasks"]:
                for row in task["files"] + task["fixtures"]:
                    product_paths.append(repo / row["path"])
            rows = ownership_rows(bound)
            provenance = {key: bound[key] for key in PROVENANCE_KEYS}
            provenance.update(template_sha256=checksum(raw_template),
                              template_path=template.as_posix(), freeze_manifest=manifest)
            # Canonicalize only the structured bindings/status; retain all supplied
            # constraints, task prose and Review Focus text, scanning them as well.
            (start, end), _ = _block_span(template, text, "post-r4-plan")
            source_lines = text.splitlines(keepends=True)
            source_lines[start:end + 1] = ["```post-r4-plan\n" + json.dumps(bound, ensure_ascii=False, indent=2) + "\n```\n"]
            text = "".join(source_lines)
            text = STATUS.sub("> PLAN STATUS: POST-R4 MATERIALIZED — NOT EXECUTION AUTHORIZATION.", text)
            text += ("\n\n## Review Focus Ownership\n\n" + _table(rows) +
                     "\n\n" + _aggregate_section(rows) +
                     "\n\nExpected: all owning tests pass; command not executed by this binder.\n\n"
                     "## Provenance\n\n```post-r4-provenance\n" + json.dumps(provenance, ensure_ascii=False, indent=2) + "\n```\n")
            # Validate the SOURCE template's prose status (still POST-R4
            # TEMPLATE), then the rendered output as a materialized plan; the
            # prose-marker rule steps aside once the status is MATERIALIZED.
            _fail(gate._document_errors(template, source_text))
            _fail(gate._document_errors(template, text))
            _fail(bound_markdown_errors(template, text))
            rendered.append((output / template.name, text))
        # Fail closed on target paths. A plan-only writer must not use a product
        # directory merely because it happens to be empty.
        if not output.parent.is_dir() or output == repo or output in (manifest_path.parent, *[p.parent for p in templates]):
            raise ValueError("output requires a distinct directory with a real parent")
        if repo in output.parents:
            root = output.relative_to(repo).parts[0]
            if root in (".git", "services", "pkg", "proto", "contracts", "deploy", "analytics", "tools", "tests", "eval", "scripts"):
                raise ValueError(f"output is in protected product/control root: {root}")
        if output.exists() and (not output.is_dir() or any(output.iterdir())):
            raise ValueError("output directory must be empty; existing evidence is not overwritten")
        if any(output == p or output in p.parents or p in output.parents for p in product_paths):
            raise ValueError("output overlaps product/fixture bindings")
        output.mkdir(exist_ok=True)
        written = []
        try:
            for path, text in rendered:
                with path.open("x", encoding="utf-8", newline="\n") as stream:
                    stream.write(text)
                written.append(path)
        except OSError:
            # Remove only files successfully created by this invocation.
            for path in written:
                path.unlink()
            raise
        return written
    except (OSError, UnicodeError) as exc:
        raise ValueError(f"materializer input/output error: {exc}") from exc


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--manifest", type=Path, required=True)
    parser.add_argument("--template", type=Path, action="append", required=True)
    parser.add_argument("--output-dir", type=Path, required=True)
    args = parser.parse_args(argv)
    try:
        paths = materialize(args.manifest, args.template, args.output_dir)
    except ValueError as exc:
        print(str(exc), file=sys.stderr)
        return 1
    for path in paths:
        print(path)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
