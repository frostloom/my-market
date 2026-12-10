"""Synthetic, offline TDD fixtures; never uses an R4 checkout or runs product commands."""
import copy
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from tools.verify.post_r4_plan_materializer import materialize, read_block
from tools.verify.platform_plan_docs import validate_documents


def digest(raw):
    return hashlib.sha256(raw).hexdigest()


def git(root, *args, **kwargs):
    return subprocess.check_output(["git", "-C", str(root), *args], **kwargs)


def synthetic_fixture(root):
    """Make only a temporary synthetic repository, with plumbing fixture objects."""
    subprocess.run(["git", "init", "-q", str(root)], check=True)
    contents = {"source.txt": b"execute()\n", "go.sum": b"fixture dependency\n",
                "schema.sql": b"fixture SQL\n", "contract.proto": b"fixture Proto\n"}
    for name, raw in contents.items():
        (root / name).write_bytes(raw)
    subprocess.run(["git", "-C", str(root), "add", *contents], check=True)
    tree = git(root, "write-tree", text=True).strip()
    env = dict(os.environ, GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.invalid",
               GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@example.invalid")
    sha = git(root, "commit-tree", tree, input="fixture baseline\n", text=True, env=env).strip()
    subprocess.run(["git", "-C", str(root), "update-ref", "HEAD", sha], check=True)
    collection = lambda name: digest((digest(contents[name]) + "  " + name + "\n").encode())
    manifest = {"git_sha": sha, "schema_sha256": collection("schema.sql"),
                "proto_sha256": collection("contract.proto"), "go_sum_sha256": digest(contents["go.sum"]),
                "docker_image_digests": {"synthetic-image": "sha256:" + "1" * 64},
                "kafka_topics": ["synthetic-fact"], "rocketmq_topics": ["synthetic-wakeup"],
                "consumer_groups": ["synthetic-worker"], "test_commands": ["synthetic-test"],
                "test_results": [{"command": "synthetic-test", "exit_code": 0, "status": "PASS",
                                  "evidence_paths": ["synthetic.log"], "unverified": ["offline fixture only"]}],
                "known_limits": ["synthetic only; no runtime acceptance"],
                "rollback_entrypoints": ["synthetic rollback"]}
    manifest_path = root / "freeze.json"
    manifest_path.write_text(json.dumps(manifest), encoding="utf-8")
    command = "./gradlew test --tests SourceTest.rejectsDuplicate"
    plan = {"format": "post-r4-plan/v1", "schema_files": ["schema.sql"], "proto_files": ["contract.proto"],
            "versions": {"Spring Boot": "3.5.0", "MyBatis": "3.0.4", "Flyway": "11.1.0", "RocketMQ": "5.1.0"},
            "tasks": [{"id": "T1", "files": [{"path": "source.txt", "action": "edit"},
                                             {"path": "SourceTest.java", "action": "create"}],
                       "signatures": ["execute()"], "field_numbers": {},
                       "test": {"path": "SourceTest.java", "class": "SourceTest", "method": "rejectsDuplicate",
                                "symbols": {"class": "planned", "method": "planned"},
                                "signature": "void rejectsDuplicate()",
                                "assertions": [{"expression": "duplicate.status", "expected": "CONFLICT"}]},
                       "fixtures": [{"path": "source.txt", "action": "read"}],
                       "prerequisites": ["pure unit test; local fake; no external service"],
                       "cleanup": "python3 -c 'assert True'",
                       "steps": [{"phase": "RED", "Run": command, "expected": "FAIL: duplicate accepted"},
                                 {"phase": "GREEN", "Run": command, "expected": "PASS: duplicate rejected"}]}],
            "review_focus": [{"case": "duplicate", "owner": "T1", "test": "SourceTest.rejectsDuplicate", "command": command}]}
    return manifest_path, manifest, plan


def template_text(plan, extra=""):
    return ("# Synthetic implementation subplan\n\n"
            "> PLAN STATUS: POST-R4 TEMPLATE — NOT EXECUTABLE YET.\n\n"
            "## Global Constraints\n\nNo execution or implementation authorization.\n\n"
            "## Task bindings\n\n```post-r4-plan\n" + json.dumps(plan, ensure_ascii=False, indent=2) +
            "\n```\n\n## Review Focus\n\nBound cases are in the ledger.\n" + extra)


class PostR4MaterializerTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.manifest_path, self.manifest, self.plan = synthetic_fixture(self.root)
        self.template = self.root / "subplan.md"
        self.output = self.root / "bound"
        self.write_template()

    def write_template(self, plan=None, extra=""):
        self.template.write_text(template_text(self.plan if plan is None else plan, extra), encoding="utf-8")

    def run_materialize(self):
        return materialize(self.manifest_path, [self.template], self.output)

    def rejects(self, diagnostic):
        with self.assertRaisesRegex(ValueError, diagnostic):
            self.run_materialize()
        self.assertFalse(self.output.exists(), "failed preflight must not write output")

    def test_materializes_only_markdown_with_provenance_and_exact_ownership(self):
        before = {p.relative_to(self.root): p.read_bytes() for p in self.root.rglob("*") if p.is_file()}
        paths = self.run_materialize()
        self.assertEqual(paths, [self.output / "subplan.md"])
        self.assertEqual(list(self.output.iterdir()), paths)
        text = paths[0].read_text()
        self.assertIn("POST-R4 MATERIALIZED", text)
        self.assertNotIn("POST-R4 TEMPLATE", text)
        self.assertIn("focus_case | task | exact_test_path | exact_test_name | command", text)
        self.assertIn("| duplicate | T1 | SourceTest.java | SourceTest.rejectsDuplicate |", text)
        self.assertIn(digest(self.manifest_path.read_bytes()), text)
        self.assertIn(self.manifest["git_sha"], text)
        # The census is bound as one digest, not as 17k embedded hashes: the
        # frozen tree is recomputed by the verifier, so the plan only records
        # the fingerprint that pins the exact set.
        # The census binds git's own object ids: that is what the verifier can
        # recompute from the frozen commit without trusting this checkout.
        census = [(name, git(self.root, "hash-object", "--", name, text=True).strip())
                  for name in ("source.txt", "go.sum", "schema.sql", "contract.proto")]
        from tools.verify.platform_plan_docs import _census_listing
        self.assertIn(digest(_census_listing(census).encode("utf-8")), text)
        self.assertNotIn("r4_owned_hashes", text)
        self.assertEqual(validate_documents(paths), [])
        for path, raw in before.items():
            self.assertEqual((self.root / path).read_bytes(), raw)
        self.assertFalse((self.root / "SourceTest.java").exists())

    def test_aggregate_covers_every_distinct_owner_test(self):
        second = copy.deepcopy(self.plan["tasks"][0])
        second["id"] = "T2"
        second["test"].update(method="rejectsLate", signature="void rejectsLate()")
        for step in second["steps"]:
            step["Run"] = "./gradlew test --tests SourceTest.rejectsLate"
        self.plan["tasks"].append(second)
        self.plan["review_focus"].append({"case": "late", "owner": "T2", "test": "SourceTest.rejectsLate", "command": second["steps"][1]["Run"]})
        self.write_template()
        text = self.run_materialize()[0].read_text()
        aggregate = "(./gradlew test --tests SourceTest.rejectsDuplicate) && (./gradlew test --tests SourceTest.rejectsLate)"
        self.assertIn(aggregate, text)
        self.assertEqual(validate_documents([self.output / "subplan.md"]), [])

    def test_go_exact_recursive_package_and_subtest_are_supported(self):
        task = self.plan["tasks"][0]
        task["files"][1]["path"] = "guard_test.go"
        task["test"].update(path="guard_test.go", **{"class": "guard", "method": "TestGuard/rejectsDuplicate",
                             "parent_function": "TestGuard", "subtest_selector": "rejectsDuplicate",
                             "signature": 'func TestGuard(t *testing.T) { t.Run("rejectsDuplicate", func(t *testing.T) {}) }'})
        command = "go test ./... -run TestGuard/rejectsDuplicate -count=1"
        for step in task["steps"]:
            step["Run"] = command
        self.plan["review_focus"][0].update(test="guard.TestGuard/rejectsDuplicate", command=command)
        self.write_template()
        self.assertEqual(validate_documents(self.run_materialize()), [])

    def test_rejects_unknown_and_nonancestor_base(self):
        self.manifest["git_sha"] = "f" * 40
        self.manifest_path.write_text(json.dumps(self.manifest))
        self.rejects("non-ancestor.*r4_base_sha")

    def test_rejects_existing_unrelated_git_object(self):
        tree = git(self.root, "write-tree", text=True).strip()
        env = dict(os.environ, GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.invalid",
                   GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@example.invalid")
        self.manifest["git_sha"] = git(self.root, "commit-tree", tree, input="unrelated\n", text=True, env=env).strip()
        self.manifest_path.write_text(json.dumps(self.manifest))
        self.rejects("non-ancestor.*r4_base_sha")

    def test_rejects_full_census_hash_drift_and_missing_file(self):
        (self.root / "source.txt").write_text("drift")
        self.rejects("R4-owned hash drift: source.txt")
        (self.root / "source.txt").unlink()
        self.rejects("R4-owned hash drift: source.txt")

    def test_rejects_rehashed_manifest_schema_drift(self):
        (self.root / "schema.sql").write_text("drift")
        self.manifest["schema_sha256"] = digest((digest(b"drift") + "  schema.sql\n").encode())
        self.manifest_path.write_text(json.dumps(self.manifest))
        self.rejects("R4-owned hash drift: schema.sql")

    def test_rejects_missing_exact_test_name(self):
        self.plan["tasks"][0]["test"].pop("method")
        self.write_template()
        self.rejects("test method requires exact name")

    def test_rejects_placeholders_in_body_ledger_comments_and_commands(self):
        for value in ("...", "corresponding tests", "TODO", "TBD", "待冻结绑定", "<test_path>", "占位值"):
            with self.subTest(value=value):
                self.write_template(extra="\n<!-- " + value + " -->\n")
                self.rejects("placeholder")
                altered = copy.deepcopy(self.plan)
                altered["tasks"][0]["steps"][1]["Run"] += " " + value
                self.write_template(altered)
                self.rejects("placeholder")

    def test_rejects_red_and_green_without_run(self):
        for index in (0, 1):
            for value in (None, ""):
                altered = copy.deepcopy(self.plan)
                if value is None:
                    altered["tasks"][0]["steps"][index].pop("Run")
                else:
                    altered["tasks"][0]["steps"][index]["Run"] = value
                self.write_template(altered)
                self.rejects("Run command")

    def test_rejects_missing_fixtures_prerequisites_cleanup(self):
        for key in ("fixtures", "prerequisites", "cleanup"):
            altered = copy.deepcopy(self.plan)
            altered["tasks"][0].pop(key)
            self.write_template(altered)
            self.rejects(key)

    def test_rejects_review_without_owner_test_or_command(self):
        for key in ("owner", "test", "command"):
            altered = copy.deepcopy(self.plan)
            altered["review_focus"][0].pop(key)
            self.write_template(altered)
            self.rejects("Review Focus.*" + key)

    def test_rejects_unknown_owner_wrong_test_and_wrong_command(self):
        for key, value in (("owner", "T99"), ("test", "SourceTest.other"), ("command", "echo SourceTest.rejectsDuplicate")):
            altered = copy.deepcopy(self.plan)
            altered["review_focus"][0][key] = value
            self.write_template(altered)
            self.rejects("Review Focus")

    def test_rejects_duplicate_focus_case(self):
        self.plan["review_focus"].append(dict(self.plan["review_focus"][0]))
        self.write_template()
        self.rejects("duplicate focus_case")

    def test_rejects_executable_product_work_in_template_status(self):
        for target in ("root", "task"):
            altered = copy.deepcopy(self.plan)
            (altered if target == "root" else altered["tasks"][0])["executable"] = True
            self.write_template(altered)
            self.rejects("POST-R4 TEMPLATE.*executable")
        self.write_template(extra="\n- [x] Execute product implementation\n")
        self.rejects("POST-R4 TEMPLATE.*executable")

    def test_rejects_forged_provenance_in_template(self):
        self.plan["r4_base_sha"] = "0" * 40
        self.write_template()
        self.rejects("template.*provenance")

    def test_rejects_missing_duplicated_or_malformed_binding_block(self):
        original = template_text(self.plan)
        for text in (original.replace("post-r4-plan", "json"), original + "\n```post-r4-plan\n{}\n```\n",
                     original.replace('"format": "post-r4-plan/v1"', '"format": "post-r4-plan/v1", "format": "duplicate"')):
            self.template.write_text(text)
            self.rejects("binding block|duplicate key")

    def test_batch_is_validated_before_any_output(self):
        bad = self.root / "bad.md"
        bad.write_text(template_text(self.plan, "\nTODO\n"))
        with self.assertRaisesRegex(ValueError, "placeholder"):
            materialize(self.manifest_path, [self.template, bad], self.output)
        self.assertFalse(self.output.exists())

    def test_rejects_colliding_output_names_and_empty_inputs(self):
        nested = self.root / "nested"
        nested.mkdir()
        other = nested / self.template.name
        other.write_text(template_text(self.plan))
        for templates in ([self.template, other], []):
            with self.assertRaisesRegex(ValueError, "duplicate output|nonempty template_paths"):
                materialize(self.manifest_path, templates, self.output)
        self.assertFalse(self.output.exists())

    def test_never_overwrites_existing_output(self):
        self.output.mkdir()
        old = self.output / "subplan.md"
        old.write_text("previous evidence")
        with self.assertRaisesRegex(ValueError, "output.*exists|output.*empty"):
            self.run_materialize()
        self.assertEqual(old.read_text(), "previous evidence")

    def test_symlink_inputs_and_output_fail_closed(self):
        alias = self.root / "alias.md"
        alias.symlink_to(self.template)
        with self.assertRaisesRegex(ValueError, "symlink"):
            materialize(self.manifest_path, [alias], self.output)
        self.output.symlink_to(self.root)
        with self.assertRaisesRegex(ValueError, "symlink"):
            self.run_materialize()

    def test_manifest_invalid_fields_results_and_duplicate_keys(self):
        for field, value in (("test_results", []), ("schema_sha256", "0" * 64),
                             ("docker_image_digests", {"image": "latest"}), ("known_limits", [])):
            altered = copy.deepcopy(self.manifest)
            altered[field] = value
            self.manifest_path.write_text(json.dumps(altered))
            self.rejects(field)
        self.manifest_path.write_text('{"git_sha":"a","git_sha":"b"}')
        self.rejects("duplicate key")

    def test_longer_and_tilde_fences_bind_without_changing_constraints(self):
        original = template_text(self.plan)
        for opening, closing in (("````post-r4-plan", "`````"), ("~~~post-r4-plan", "~~~~")):
            self.template.write_text(original.replace("```post-r4-plan", opening).replace("\n```\n", "\n" + closing + "\n"))
            paths = self.run_materialize()
            self.assertEqual(validate_documents(paths), [])
            paths[0].unlink()
            self.output.rmdir()

    def test_status_and_generated_sections_cannot_be_hidden_or_forged(self):
        original = template_text(self.plan)
        for text in (original.replace("> PLAN STATUS:", "<!-- PLAN STATUS:").replace("NOT EXECUTABLE YET.", "NOT EXECUTABLE YET. -->"),
                     original + "\n```post-r4-provenance\n{}\n```\n"):
            self.template.write_text(text)
            self.rejects("status|STATUS|provenance")

    def test_html_comment_tokens_in_json_strings_are_not_stripped(self):
        self.plan["tasks"][0]["signatures"] = ["renderLiteral('<!-- retained -->')"]
        self.write_template()
        self.rejects("placeholder")
        from tools.verify.post_r4_plan_materializer import read_block
        parsed = read_block(self.template, self.template.read_text(), "post-r4-plan")
        self.assertEqual(parsed["tasks"][0]["signatures"], self.plan["tasks"][0]["signatures"])

    def test_rejects_malformed_shapes_with_specific_valueerror(self):
        for key, value in (("tasks", None), ("review_focus", [None]), ("versions", [])):
            altered = copy.deepcopy(self.plan)
            altered[key] = value
            self.write_template(altered)
            self.rejects("tasks|Review Focus|versions")

    def test_rejects_unowned_review_focus_markdown_rows(self):
        self.write_template(extra="\n| Focus case | Owner | Verification |\n| --- | --- | --- |\n| extra case | | |\n")
        self.rejects("Review Focus")

    def test_owning_command_must_be_real_test_invocation_not_echo(self):
        command = "echo SourceTest.rejectsDuplicate"
        for step in self.plan["tasks"][0]["steps"]:
            step["Run"] = command
        self.plan["review_focus"][0]["command"] = command
        self.write_template()
        self.rejects("Review Focus.*test command")

    def test_aggregate_shell_comment_cannot_swallow_later_tests(self):
        command = "./gradlew test --tests SourceTest.rejectsDuplicate # no later command"
        for step in self.plan["tasks"][0]["steps"]:
            step["Run"] = command
        self.plan["review_focus"][0]["command"] = command
        self.write_template()
        text = self.run_materialize()[0].read_text()
        self.assertIn(command + "\n)", text)
        self.assertEqual(validate_documents([self.output / "subplan.md"]), [])

    def test_command_mentions_and_duplicate_test_invocations_do_not_bind(self):
        for command in ("echo ./gradlew test --tests SourceTest.rejectsDuplicate",
                        "printf '%s' './gradlew test --tests SourceTest.rejectsDuplicate'",
                        "./gradlew test --tests SourceTest.rejectsDuplicate && ./gradlew test --tests SourceTest.other"):
            altered = copy.deepcopy(self.plan)
            for step in altered["tasks"][0]["steps"]:
                step["Run"] = command
            altered["review_focus"][0]["command"] = command
            self.write_template(altered)
            self.rejects("Review Focus.*test command")

    def test_bound_offline_gate_rejects_removed_red_fixture_and_cleanup(self):
        from tools.verify.post_r4_plan_materializer import read_block
        output = self.run_materialize()[0]
        original = output.read_text()
        bound = read_block(output, original, "post-r4-plan")
        for key in ("fixtures", "prerequisites", "cleanup", "steps"):
            altered = copy.deepcopy(bound)
            altered["tasks"][0].pop(key)
            output.write_text(original.replace(json.dumps(bound, ensure_ascii=False, indent=2), json.dumps(altered, ensure_ascii=False, indent=2)))
            self.assertTrue(validate_documents([output]), key)
        altered = copy.deepcopy(bound)
        altered["tasks"][0]["steps"].pop(0)
        output.write_text(original.replace(json.dumps(bound, ensure_ascii=False, indent=2), json.dumps(altered, ensure_ascii=False, indent=2)))
        self.assertIn("RED", "\n".join(validate_documents([output])))

    def test_output_must_not_be_under_product_or_git_roots(self):
        for root in ("services", ".git", "proto", "deploy"):
            folder = self.root / root
            folder.mkdir(exist_ok=True)
            with self.assertRaisesRegex(ValueError, "output.*product|output.*protected"):
                materialize(self.manifest_path, [self.template], folder / "bound")
            self.assertFalse((folder / "bound").exists())

    def test_manifest_may_record_honest_failures(self):
        """A FAIL result is legal evidence, so binding must not demand all PASS.

        The Manifest schema enumerates PASS/FAIL/NOT_RUN/UNVERIFIED. A real
        baseline recorded three FAILs — the seckill suite, the owned-schema
        run and smoke-r4 — and the gate rejected the whole manifest for it.
        Demanding every result be PASS would force the collector to either
        drop evidence or lie, which is the opposite of what a freeze is for.
        """
        altered = copy.deepcopy(self.manifest)
        altered["test_results"].append({
            "command": "bash scripts/smoke-r4.sh",
            "exit_code": 1,
            "status": "FAIL",
            "evidence_paths": ["synthetic.log"],
            "unverified": ["MALL_40001 under managed ingress"],
        })
        altered["test_commands"] = [r["command"] for r in altered["test_results"]]
        self.manifest_path.write_text(json.dumps(altered))
        paths = self.run_materialize()
        self.assertEqual(validate_documents(paths), [])

    def test_manifest_known_limits_are_prose_not_placeholders(self):
        """known_limits and rollback_entrypoints quote real commands verbatim.

        A rollback entrypoint like `seckillctl end -activity=<id>` uses a
        metavariable because the id is supplied at run time, and a known limit
        may quote `./services/mall-seckill/...` because that is the package
        pattern the command took. Neither is an unfilled binding. The
        placeholder scan applies to the plan's own bindings; the manifest is
        checked by its schema and by the census, not by that rule.
        """
        altered = copy.deepcopy(self.manifest)
        altered["known_limits"] = [
            "CI never ran ./services/mall-seckill/... so the package landed red",
            "performance gate not met; see load report",
        ]
        altered["rollback_entrypoints"] = [
            "scripts/seckillctl end -activity=<id> (private project only)",
            "git revert <sha> on main for a code-level rollback",
        ]
        self.manifest_path.write_text(json.dumps(altered))
        paths = self.run_materialize()
        self.assertEqual(validate_documents(paths), [])

    def test_manifest_is_not_part_of_its_own_census(self):
        """A manifest cannot be hashed by the census it defines.

        r4_base_sha is Manifest.git_sha, and the census is the tree at that
        commit. Once a manifest has been committed, re-freezing it changes its
        bytes — so the next manifest records a census containing the PREVIOUS
        manifest's hash, and the validator compares that stale hash against the
        new file and reports drift on the one file that is guaranteed to have
        changed. The freeze is then impossible to perform twice.

        The fixture reproduces exactly that: commit a manifest, re-freeze on top
        of it, and require the second freeze to bind.
        """
        manifest = dict(self.manifest)
        env = dict(os.environ, GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.invalid",
                   GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@example.invalid")

        def commit(message, parent=None):
            subprocess.run(["git", "-C", str(self.root), "add", "-A"], check=True)
            tree = git(self.root, "write-tree", text=True).strip()
            args = ["commit-tree", tree] + (["-p", parent] if parent else [])
            sha = git(self.root, *args, input=message, text=True, env=env).strip()
            subprocess.run(["git", "-C", str(self.root), "update-ref", "HEAD", sha], check=True)
            return sha

        # First freeze: the manifest is committed, so it is in the tree.
        first = commit("first manifest\n")
        manifest["git_sha"] = first
        self.manifest_path.write_text(json.dumps(manifest))
        # Second freeze: HEAD now contains the first manifest, so the census
        # for `second` includes a manifest whose bytes are about to change.
        second = commit("second manifest\n", parent=first)
        manifest["git_sha"] = second
        self.manifest_path.write_text(json.dumps(manifest))

        paths = self.run_materialize()
        bound = read_block(paths[0], paths[0].read_text(), "post-r4-plan")
        self.assertIn(self.manifest_path.name, git(self.root, "ls-tree", "-r", "--name-only", second, text=True))
        self.assertIn("r4_owned_digest", bound)
        self.assertNotIn("r4_owned_hashes", bound)
        self.assertEqual(validate_documents(paths), [])

    def test_consistent_unresolved_test_identifiers_fail_materialization_and_offline(self):
        from tools.verify.post_r4_plan_materializer import read_block
        from tools.verify.platform_plan_docs import validate_materialized_plan
        output = self.run_materialize()[0]
        original = output.read_text()
        bound = read_block(output, original, "post-r4-plan")
        output.unlink()
        self.output.rmdir()
        for name in ("test_TBD", "rejectsTBDDuplicate", "test_TODO", "rejectsTODODuplicate", "test_placeholder"):
            with self.subTest(name=name):
                altered = copy.deepcopy(self.plan)
                altered["tasks"][0]["test"].update(method=name, signature=f"void {name}()")
                for step in altered["tasks"][0]["steps"]:
                    step["Run"] = f"./gradlew test --tests SourceTest.{name}"
                altered["review_focus"][0].update(test=f"SourceTest.{name}", command=altered["tasks"][0]["steps"][1]["Run"])
                self.write_template(altered)
                self.rejects("placeholder")
                output.parent.mkdir(exist_ok=True)
                output.write_text(original.replace("rejectsDuplicate", name))
                self.assertIn("placeholder", "\n".join(validate_documents([output])))
                changed_bound = json.loads(json.dumps(bound).replace("rejectsDuplicate", name))
                self.assertIn("placeholder", "\n".join(validate_materialized_plan(changed_bound, self.root)))
                output.unlink()
                self.output.rmdir()

    def test_go_owning_command_must_execute_and_propagate_failure(self):
        from tools.verify.platform_plan_docs import _go_run_selector
        task = self.plan["tasks"][0]
        task["files"][1]["path"] = "guard_test.go"
        task["test"].update(path="guard_test.go", **{"class": "guard", "method": "TestGuard/rejectsDuplicate",
            "parent_function": "TestGuard", "subtest_selector": "rejectsDuplicate",
            "signature": 'func TestGuard(t *testing.T) { t.Run("rejectsDuplicate", func(t *testing.T) {}) }'})
        base = "go test ./... -run TestGuard/rejectsDuplicate -count=1"
        for command in ("true || " + base, base + " || true", "false && " + base,
                        base + "; true", base + " | tee log.txt", "echo " + base):
            with self.subTest(command=command):
                for step in task["steps"]:
                    step["Run"] = command
                self.plan["review_focus"][0].update(test="guard.TestGuard/rejectsDuplicate", command=command)
                self.write_template()
                self.rejects("Review Focus.*test command|Run must select")
        # Legacy selector discovery remains unchanged; the owning-command gate is stricter.
        self.assertEqual(_go_run_selector("true || " + base), "TestGuard/rejectsDuplicate")
        self.assertEqual(_go_run_selector(base + " || true"), "TestGuard/rejectsDuplicate")
        for prefix in ("", "CGO_ENABLED=0 ", "env CGO_ENABLED=0 ", "time ", "cd . && "):
            for step in task["steps"]:
                step["Run"] = prefix + base
            self.plan["review_focus"][0].update(command=prefix + base)
            self.write_template()
            paths = self.run_materialize()
            self.assertEqual(validate_documents(paths), [])
            paths[0].unlink()
            self.output.rmdir()

    def test_review_focus_source_rows_require_exact_path_name_and_command(self):
        command = self.plan["review_focus"][0]["command"]
        for headers, row in (
                ("focus_case | task | exact_test_path | exact_test_name", "duplicate | T1 | SourceTest.java | SourceTest.rejectsDuplicate"),
                ("focus_case | task | exact_test_path | exact_test_name | command", "duplicate | T1 | Wrong.java | SourceTest.wrong | echo PASS"),
                ("Focus case | Owner | Verification", "duplicate | T1 | checked")):
            self.write_template(extra="\n| " + headers + " |\n| " + " | ".join(["---"] * len(headers.split("|"))) + " |\n| " + row + " |\n")
            self.rejects("Review Focus")
        self.write_template(extra="\n| focus_case | task | exact_test_path | exact_test_name | command |\n| --- | --- | --- | --- | --- |\n| duplicate | T1 | SourceTest.java | SourceTest.rejectsDuplicate | " + command + " |\n")
        paths = self.run_materialize()
        original = paths[0].read_text()
        self.assertEqual(validate_documents(paths), [])
        # Contradict only the source row; the generated ownership table remains correct.
        paths[0].write_text(original.replace("SourceTest.java | SourceTest.rejectsDuplicate | " + command,
                                            "Wrong.java | SourceTest.wrong | echo PASS", 1))
        self.assertIn("Review Focus", "\n".join(validate_documents(paths)))

    def test_go_ownership_rejects_list_exec_and_accepts_execution_flags(self):
        task = self.plan["tasks"][0]
        task["files"][1]["path"] = "guard_test.go"
        task["test"].update(path="guard_test.go", **{"class": "guard", "method": "TestGuard/rejectsDuplicate",
            "parent_function": "TestGuard", "subtest_selector": "rejectsDuplicate",
            "signature": 'func TestGuard(t *testing.T) { t.Run("rejectsDuplicate", func(t *testing.T) {}) }'})
        base = "go test ./... -run TestGuard/rejectsDuplicate -count=1"
        self.plan["review_focus"][0]["test"] = "guard.TestGuard/rejectsDuplicate"
        for flags in ("-list .", "-list=.", "--list .", "--list=.",
                      "-exec /usr/bin/true", "-exec=/bin/true", "--exec /usr/bin/true", "--exec=/bin/true"):
            with self.subTest(flags=flags):
                command = base + " " + flags
                for step in task["steps"]:
                    step["Run"] = command
                self.plan["review_focus"][0]["command"] = command
                self.write_template()
                try:
                    self.rejects("Review Focus.*test command")
                finally:
                    # Preserve independent RED evidence if an unsafe command writes output.
                    if self.output.exists():
                        for path in self.output.iterdir():
                            path.unlink()
                        self.output.rmdir()
        for flags in ("-v", "-race", "-timeout 60s", "-tags integration", "-v -race -timeout 60s -tags integration"):
            with self.subTest(flags=flags):
                command = base + " " + flags
                for step in task["steps"]:
                    step["Run"] = command
                self.plan["review_focus"][0]["command"] = command
                self.write_template()
                paths = self.run_materialize()
                original = paths[0].read_text()
                self.assertEqual(validate_documents(paths), [])
                # A valid output mutated to use a bypass flag must fail offline too.
                paths[0].write_text(original.replace(command, command + " -list ."))
                self.assertTrue(validate_documents(paths))
                paths[0].unlink()
                self.output.rmdir()

    def test_review_focus_nested_scope_rejects_rows_without_overreach(self):
        table = ("\n| focus_case | task | exact_test_path | exact_test_name | command |\n"
                 "| --- | --- | --- | --- | --- |\n"
                 "| duplicate | T1 | Wrong.java | SourceTest.wrong | echo PASS |\n")
        for heading in ("### Exact bindings", "#### Detailed bindings"):
            with self.subTest(heading=heading):
                self.write_template(extra="\n" + heading + "\n" + table)
                try:
                    self.rejects("Review Focus")
                finally:
                    if self.output.exists():
                        for path in self.output.iterdir():
                            path.unlink()
                        self.output.rmdir()
        for heading in ("## Other", "# Other"):
            with self.subTest(heading=heading):
                self.write_template(extra="\n" + heading + "\n" + table)
                paths = self.run_materialize()
                original = paths[0].read_text()
                self.assertEqual(validate_documents(paths), [])
                paths[0].write_text(original.replace(heading, "### Exact bindings", 1))
                self.assertIn("Review Focus", "\n".join(validate_documents(paths)))
                paths[0].unlink()
                self.output.rmdir()

    def test_test_bdd_flow_is_a_concrete_identifier_not_a_marker(self):
        task = self.plan["tasks"][0]
        task["test"].update(method="TestBddFlow", signature="void TestBddFlow()")
        command = "./gradlew test --tests SourceTest.TestBddFlow"
        for step in task["steps"]:
            step["Run"] = command
        self.plan["review_focus"][0].update(test="SourceTest.TestBddFlow", command=command)
        self.write_template()
        self.assertEqual(validate_documents(self.run_materialize()), [])

    def test_go_ownership_rejects_goflags_and_skip_bypasses(self):
        from tools.verify.post_r4_plan_materializer import _real_test_command
        task = self.plan["tasks"][0]
        task["files"][1]["path"] = "guard_test.go"
        task["test"].update(path="guard_test.go", **{"class": "guard", "method": "TestGuard/rejectsDuplicate",
            "parent_function": "TestGuard", "subtest_selector": "rejectsDuplicate",
            "signature": 'func TestGuard(t *testing.T) { t.Run("rejectsDuplicate", func(t *testing.T) {}) }'})
        base = "go test ./... -run TestGuard/rejectsDuplicate -count=1"
        self.plan["review_focus"][0]["test"] = "guard.TestGuard/rejectsDuplicate"
        commands = [prefix + base for prefix in (
            "env GOFLAGS=-list=. ", "env GOFLAGS=-exec=/bin/true ",
            "GOFLAGS='-race -list .' ", 'env GOFLAGS="--exec /bin/true" ',
            "env GOFLAGS:--list=. ", "env GOFLAGS:'-race --exec=/bin/true' ",
            "env GOFLAGS=-skip=TestGuard ")]
        commands += [base + " " + flags for flags in (
            "-skip TestGuard/rejectsDuplicate", "-skip=TestGuard/rejectsDuplicate",
            "--skip TestGuard/rejectsDuplicate", "--skip=TestGuard/rejectsDuplicate")]
        for command in commands:
            with self.subTest(command=command):
                self.assertFalse(_real_test_command(command, task["test"]))
                for step in task["steps"]:
                    step["Run"] = command
                self.plan["review_focus"][0]["command"] = command
                self.write_template()
                self.rejects("Review Focus.*test command|Run must select")
        for prefix in ("env GOFLAGS=-race ", "env CGO_ENABLED=0 GOFLAGS=-count=1 ",
                       'env GOFLAGS="-race -count=1" '):
            command = prefix + base
            self.assertTrue(_real_test_command(command, task["test"]))
            for step in task["steps"]:
                step["Run"] = command
            self.plan["review_focus"][0]["command"] = command
            self.write_template()
            paths = self.run_materialize()
            original = paths[0].read_text()
            self.assertEqual(validate_documents(paths), [])
            paths[0].write_text(original.replace(command, command + " -skip TestGuard"))
            self.assertTrue(validate_documents(paths))
            paths[0].unlink()
            self.output.rmdir()

    def test_go_ownership_flag_values_are_not_banned_flags(self):
        from tools.verify.post_r4_plan_materializer import _real_test_command
        test = {"parent_function": "TestGuard", "method": "TestGuard/skip-list"}
        command = "go test ./pkg/-list/... -run TestGuard/skip-list -count=1 -v"
        self.assertTrue(_real_test_command(command, test))
        self.assertTrue(_real_test_command("go test ./... -run=-list -count=1", {"parent_function": "TestGuard", "method": "-list"}))
        self.assertTrue(_real_test_command("go test ./... -run '-list' -count=1", {"parent_function": "TestGuard", "method": "-list"}))
        self.assertTrue(_real_test_command("env GOFLAGS='-tags -list' " + command, test))
        task = self.plan["tasks"][0]
        task["files"][1]["path"] = "guard_test.go"
        task["test"].update(path="guard_test.go", **{"class": "guard", "method": "TestGuard/skip-list",
            "parent_function": "TestGuard", "subtest_selector": "skip-list",
            "signature": 'func TestGuard(t *testing.T) { t.Run("skip-list", func(t *testing.T) {}) }'})
        for step in task["steps"]:
            step["Run"] = command
        self.plan["review_focus"][0].update(test="guard.TestGuard/skip-list", command=command)
        self.write_template()
        self.assertEqual(validate_documents(self.run_materialize()), [])

    def test_materializes_under_each_real_template_plan_name(self):
        # F1 regression: the source filename may itself be a protected template
        # plan; rendering swaps the prose status to POST-R4 MATERIALIZED, and the
        # materializer must still accept its own valid ledger under that name.
        names = (
            "2026-12-01-身份契约与Java工程基础.md",
            "2026-12-01-Java商城与核心交易.md",
            "2026-12-01-事件分析AI客服前端与K8s.md",
        )
        for index, name in enumerate(names):
            with self.subTest(name=name):
                template = self.root / name
                template.write_text(template_text(self.plan), encoding="utf-8")
                output = self.root / ("out-%d" % index)
                paths = materialize(self.manifest_path, [template], output)
                self.assertEqual(paths, [output / name])
                text = paths[0].read_text(encoding="utf-8")
                self.assertIn("PLAN STATUS: POST-R4 MATERIALIZED", text)
                self.assertEqual(validate_documents(paths), [])

    def test_template_documents_accepted_lexical_limitations(self):
        path = Path(__file__).resolve().parents[3] / "docs/architecture/planning/post-r4-plan-template.md"
        text = path.read_text()
        for phrase in ("accepted limitations", "lexical", "shell functions", "aliases", "nested eval", "wrapper scripts"):
            self.assertIn(phrase, text)
        self.assertEqual(validate_documents([path]), [])

    def test_template_documents_ledger_contract_and_field_grammar(self):
        path = Path(__file__).resolve().parents[3] / "docs/architecture/planning/post-r4-plan-template.md"
        text = path.read_text(encoding="utf-8")
        # (b) A fenced skeleton lists every required key so a code-naive author
        # can produce a valid ledger; it is documentation, not a live plan.
        self.assertIn("```post-r4-plan", text)
        skeleton = read_block(path, text, "post-r4-plan")
        self.assertEqual(skeleton.get("format"), "post-r4-plan/v1")
        self.assertEqual(skeleton.get("status"), "POST-R4 MATERIALIZED")
        for key in ("schema_files", "proto_files", "versions", "tasks", "review_focus"):
            self.assertIn(key, skeleton)
        task = skeleton["tasks"][0]
        for key in ("id", "files", "signatures", "field_numbers", "test", "fixtures",
                    "prerequisites", "cleanup", "steps"):
            self.assertIn(key, task)
        for key in ("path", "class", "method", "symbols", "signature", "assertions"):
            self.assertIn(key, task["test"])
        self.assertEqual(set(task["test"]["symbols"]), {"class", "method"})
        self.assertEqual({step["phase"] for step in task["steps"]}, {"RED", "GREEN"})
        for step in task["steps"]:
            self.assertEqual(set(step), {"phase", "Run", "expected"})
        self.assertEqual(set(skeleton["review_focus"][0]), {"case", "owner", "test", "command"})
        self.assertIn("```post-r4-provenance", text)
        provenance = read_block(path, text, "post-r4-provenance")
        for key in ("manifest_path", "manifest_sha256", "r4_base_sha", "r4_owned_digest"):
            self.assertIn(key, provenance)
        # The skeleton is inert: the template stays a non-executable document.
        self.assertEqual(validate_documents([path]), [])
        # (M4) Grammar note for the normative blocks.
        for phrase in ("subject", "polarity", "claim", "closed subject vocabulary",
                       "validator edit", "contracts/README.md", "not parsed"):
            self.assertIn(phrase, text)

    def test_goflags_assignments_keep_independent_boundaries_and_override_order(self):
        from tools.verify.post_r4_plan_materializer import _real_test_command
        task = self.plan["tasks"][0]
        task["files"][1]["path"] = "guard_test.go"
        task["test"].update(path="guard_test.go", **{"class": "guard", "method": "TestGuard/rejectsDuplicate",
            "parent_function": "TestGuard", "subtest_selector": "rejectsDuplicate",
            "signature": 'func TestGuard(t *testing.T) { t.Run("rejectsDuplicate", func(t *testing.T) {}) }'})
        base = "go test ./... -run TestGuard/rejectsDuplicate -count=1"
        self.plan["review_focus"][0]["test"] = "guard.TestGuard/rejectsDuplicate"
        for prefix in (
                "env GOFLAGS=-tags GOFLAGS=-list=. ",
                "env GOFLAGS=-tags GOFLAGS=-exec=/bin/true ",
                "env GOFLAGS=-tags GOFLAGS=-skip=x ",
                "env GOFLAGS=-list=. GOFLAGS=-race ",
                "env GOFLAGS=-exec=/bin/true GOFLAGS=-count=1 ",
                "env GOFLAGS=-skip=x GOFLAGS=-tags=integration ",
                "env GOFLAGS=-skip=x ", "GOFLAGS=-list=. "):
            with self.subTest(prefix=prefix):
                command = prefix + base
                self.assertFalse(_real_test_command(command, task["test"]))
                for step in task["steps"]:
                    step["Run"] = command
                self.plan["review_focus"][0]["command"] = command
                self.write_template()
                self.rejects("Review Focus.*test command")
        for prefix in ("env GOFLAGS=-race GOFLAGS=-count=1 ",
                       "env GOFLAGS='-tags integration' ",
                       "env GOFLAGS='-tags integration' GOFLAGS=-race ",
                       "GOFLAGS=-race "):
            with self.subTest(prefix=prefix):
                command = prefix + base
                self.assertTrue(_real_test_command(command, task["test"]))
                for step in task["steps"]:
                    step["Run"] = command
                self.plan["review_focus"][0]["command"] = command
                self.write_template()
                paths = self.run_materialize()
                original = paths[0].read_text()
                self.assertEqual(validate_documents(paths), [])
                bad_command = "env GOFLAGS=-tags GOFLAGS=-list=. " + base
                paths[0].write_text(original.replace(command, bad_command))
                self.assertTrue(validate_documents(paths))
                paths[0].unlink()
                self.output.rmdir()
        # A value inside one assignment is not the following shell argument.
        self.assertFalse(_real_test_command("env GOFLAGS=-tags integration " + base, task["test"]))

    def test_does_not_run_tests_or_install_dependencies(self):
        actual = subprocess.run
        observed = []
        def read_only_git(args, *rest, **kwargs):
            observed.append(args)
            self.assertEqual(args[0], "git")
            self.assertIn(args[3], ("rev-parse", "merge-base", "ls-tree", "diff"))
            return actual(args, *rest, **kwargs)
        with patch("subprocess.run", side_effect=read_only_git):
            self.run_materialize()
        self.assertTrue(observed)

    def test_cli_uses_same_api_and_diagnostics(self):
        script = Path(__file__).resolve().parents[1] / "post_r4_plan_materializer.py"
        command = ["python3", str(script), "--manifest", str(self.manifest_path), "--template", str(self.template), "--output-dir", str(self.output)]
        result = subprocess.run(command, capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        (self.root / "source.txt").write_text("drift")
        result = subprocess.run(command, capture_output=True, text=True)
        self.assertEqual(result.returncode, 1)
        self.assertNotIn("Traceback", result.stderr)
        self.assertIn("R4-owned hash drift", result.stderr)


if __name__ == "__main__":
    unittest.main()
