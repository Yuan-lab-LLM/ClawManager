import copy
import json
from pathlib import Path
import runpy
import unittest


ROOT = Path(__file__).resolve().parents[1]
REGISTER = runpy.run_path(str(ROOT / "scripts/system-backup-trial-register.py"))
EXAMPLE = ROOT / "deployments/k8s/system-backup-trial-registration.example.json"


class TrialRegistrationTests(unittest.TestCase):
    def setUp(self):
        self.config = json.loads(EXAMPLE.read_text(encoding="utf-8"))
        REGISTER["validate"](self.config)

    def test_catalog_pin_and_workspace_modes_are_fully_rendered(self):
        source = REGISTER["registration_manifests"](self.config, "source")
        target = REGISTER["registration_manifests"](self.config, "target")
        for result in (source, target):
            self.assertNotIn("${", result)
            self.assertIn('value: "' + self.config["migration_catalog_sha256"] + '"', result)
            self.assertIn("suspend: true", result)
            self.assertIn("defaultMode: 288", result)
        self.assertNotIn("/trial/workspace", source)
        self.assertIn("/trial/workspace", target)
        self.assertIn("mountPath: /trial/archive-write\n              readOnly: false", source)
        self.assertIn("mountPath: /trial/archive-write\n              readOnly: true", target)

    def test_same_cluster_delegates_only_named_source_key(self):
        source = REGISTER["registration_manifests"](self.config, "source")
        role, binding = [json.loads(part) for part in source.split("\n---\n")[-2:]]
        self.assertEqual(role["rules"], [{"apiGroups": [""], "resources": ["secrets"], "resourceNames": ["trial-key"], "verbs": ["get"]}])
        self.assertEqual(binding["subjects"][0]["namespace"], self.config["target"]["namespace"])
        self.config["target"]["cluster"] = "another-cluster"
        self.assertNotIn("-target-key", REGISTER["registration_manifests"](self.config, "source"))

    def test_ai_gateway_is_an_optional_source_scope(self):
        self.config["source"]["ai_gateway_backup"] = True
        REGISTER["validate"](self.config)
        self.config["source"]["ai_gateway_backup"] = "true"
        with self.assertRaisesRegex(ValueError, "source.ai_gateway_backup must be a boolean"):
            REGISTER["validate"](self.config)
        self.config["source"]["ai_gateway_backup"] = True
        self.config["target"]["ai_gateway_backup"] = True
        with self.assertRaises(ValueError):
            REGISTER["validate"](self.config)

    def test_platform_resources_is_an_optional_source_scope(self):
        self.config["source"]["resources_backup"] = True
        REGISTER["validate"](self.config)
        self.config["source"]["resources_backup"] = 1
        with self.assertRaisesRegex(ValueError, "source.resources_backup must be a boolean"):
            REGISTER["validate"](self.config)
        self.config["source"]["resources_backup"] = True
        self.config["target"]["resources_backup"] = True
        with self.assertRaises(ValueError):
            REGISTER["validate"](self.config)

    def test_extensions_require_their_parent_scope_and_source_registration(self):
        source, target = self.config["source"], self.config["target"]
        source["openclaw_config_backup"] = True
        with self.assertRaisesRegex(ValueError, "source.openclaw_config_backup requires source.skill_hub_backup"):
            REGISTER["validate"](self.config)
        source["skill_hub_backup"], target["skill_hub_claim"] = True, "trial-skill-hub"
        source["site_settings_backup"] = True
        with self.assertRaisesRegex(ValueError, "source.site_settings_backup requires source.resources_backup"):
            REGISTER["validate"](self.config)
        source["resources_backup"] = True
        REGISTER["validate"](self.config)
        target["site_settings_backup"] = True
        with self.assertRaises(ValueError):
            REGISTER["validate"](self.config)

    def test_skill_hub_requires_dedicated_target_storage(self):
        source, target = self.config["source"], self.config["target"]
        source["skill_hub_backup"] = True
        with self.assertRaisesRegex(ValueError, "dedicated target.skill_hub_claim"):
            REGISTER["validate"](self.config)
        target["skill_hub_claim"] = target["artifact_claim"]
        with self.assertRaisesRegex(ValueError, "overlaps the archive"):
            REGISTER["validate"](self.config)
        target["skill_hub_claim"] = "trial-skill-hub"
        REGISTER["validate"](self.config)
        for page_upload in (False, True):
            volumes, mounts, settings = REGISTER["app_materials"](self.config, "target", artifact_import=page_upload)
            self.assertTrue(any(vol["name"] == "trial-skill-hub" and vol["persistentVolumeClaim"]["claimName"] == "trial-skill-hub" for vol in volumes))
            self.assertTrue(any(mount["name"] == "trial-skill-hub" and not mount.get("readOnly", False) for mount in mounts))
            self.assertTrue(any(var["name"] == "SYSTEM_BACKUP_TRIAL_SKILL_HUB_ROOT" for var in settings))

    def test_placeholders_do_not_include_sql_owner_or_secret_material(self):
        items = REGISTER["placeholders"](self.config, "target")["items"]
        self.assertEqual({item["metadata"]["name"] for item in items}, {"trial-key", "trial-target-reader", "trial-target-writer", "trial-target-runtime"})
        self.assertTrue(all(item["type"] == "Opaque" and "data" not in item and "stringData" not in item for item in items))

    def test_runtime_activation_grants_access_to_only_the_registered_deployment(self):
        target = self.config["target"]
        target["runtime_activation"] = {"deployment": "clawmanager", "container": "app",
                                        "uid": "77777777-8888-4999-8aaa-bbbbbbbbbbbb"}
        REGISTER["validate"](self.config)
        specs = REGISTER["registration_manifests"](self.config, "target").split("\n---\n")
        role, binding = (json.loads(spec) for spec in specs[-2:])
        self.assertEqual(role["rules"], [{"apiGroups": ["apps"], "resources": ["deployments"],
                                          "resourceNames": ["clawmanager"], "verbs": ["get", "patch"]}])
        self.assertEqual(binding["subjects"], [{"kind": "ServiceAccount", "name": target["service_account"],
                                                "namespace": target["namespace"]}])
        deployment = self.deployment("target")
        REGISTER["app_patch"](self.config, "target", deployment, "app")
        deployment["metadata"]["name"] = "different"
        with self.assertRaisesRegex(ValueError, "registered runtime activation target"):
            REGISTER["app_patch"](self.config, "target", deployment, "app")

    def test_start_inspection_reads_only_named_target_resources(self):
        self.config["instance_contents"] = [{"target_workspace_claim": "fixture-pro-restored"}]
        specs = REGISTER["registration_manifests"](self.config, "target").split("\n---\n")
        role, binding = (json.loads(spec) for spec in specs[-2:])
        target = self.config["target"]
        self.assertEqual(role["metadata"]["namespace"], target["namespace"])
        self.assertEqual(role["rules"], [
            {"apiGroups": ["apps"], "resources": ["deployments"], "verbs": ["get"],
             "resourceNames": ["hermes-runtime", "openclaw-runtime", "opencode-runtime", "deepseek-harness-runtime"]},
            {"apiGroups": [""], "resources": ["persistentvolumeclaims"], "verbs": ["get"],
             "resourceNames": sorted(["fixture-pro-restored", target["workspace_claim"]])},
        ])
        self.assertEqual(binding["subjects"], [{"kind": "ServiceAccount", "name": target["service_account"],
                                                "namespace": target["namespace"]}])

    def test_team_registration_binds_snapshot_and_target_redis(self):
        source, target = self.config["source"], self.config["target"]
        source["workspace_claim"] = "stopped-team-snapshot"
        source["team_backup"] = {
            "team_id": 7, "user_id": 12, "source_claim": "clawreef-team-7-shared",
            "stop_operation_id": "77777777-8888-4999-8aaa-bbbbbbbbbbbb",
            "snapshot_claim_uid": "77777777-8888-4999-8aaa-bbbbbbbbbbbc",
            "snapshot_at": "2026-12-04T15:00:00+08:00",
        }
        target["team_redis_secret"] = "trial-team-redis-credentials"
        target["runtime_activation"] = {
            "deployment": "clawmanager", "container": "app", "enable_runtime_pools": True,
            "uid": "77777777-8888-4999-8aaa-bbbbbbbbbbbd",
        }
        target["workspace_storage_class"] = target["instance_storage_class"]
        REGISTER["validate"](self.config)
        volumes, mounts, _ = REGISTER["app_materials"](self.config, "source")
        snapshot, = [v for v in volumes if v["name"] == "trial-team-source"]
        self.assertEqual(snapshot["persistentVolumeClaim"], {"claimName": "stopped-team-snapshot", "readOnly": True})
        mount, = [m for m in mounts if m["name"] == "trial-team-source"]
        self.assertEqual(mount["subPath"], "teams/user-12/team-7-shared")
        self.assertTrue(mount["readOnly"])
        _, mounts, env = REGISTER["app_materials"](self.config, "target")
        self.assertIn("/run/clawmanager-trial/workspace", {mount["mountPath"] for mount in mounts})
        self.assertIn("SYSTEM_BACKUP_TRIAL_TEAM_REDIS_URL_FILE", {value["name"] for value in env})
        name = "clawmanager-controlplane-leader"
        names = [name, "clawmanager-runtime-scheduler"]
        self.assertIn({"name": "CLAWMANAGER_LEADER_LEASE_NAME", "value": name}, env)
        specs = REGISTER["registration_manifests"](self.config, "target").split("\n---\n")
        leader, scheduler, role, binding = (json.loads(spec) for spec in specs[-4:])
        for lease, lease_name in zip((leader, scheduler), names):
            self.assertEqual(lease["kind"], "Lease")
            self.assertEqual(lease["metadata"], {"namespace": target["namespace"], "name": lease_name})
        self.assertEqual(role["metadata"]["namespace"], target["namespace"])
        self.assertEqual(role["rules"], [
            {"apiGroups": ["coordination.k8s.io"], "resources": ["leases"], "resourceNames": names, "verbs": ["get", "update"]},
            {"apiGroups": [""], "resources": ["endpoints"], "resourceNames": ["clawmanager-gateway"], "verbs": ["get"]},
        ])
        self.assertEqual(binding["subjects"], [{"kind": "ServiceAccount", "name": target["service_account"],
                                                "namespace": target["namespace"]}])
        self.assertNotIn(name, REGISTER["registration_manifests"](self.config, "source"))
        bus = REGISTER["placeholders"](self.config, "target")["items"][-1]["metadata"]
        self.assertEqual(bus["namespace"], target["namespace"] + "-user-12")
        self.assertEqual(bus["name"], "clawreef-team-7-bus")
        target["runtime_activation"]["enable_runtime_pools"] = False
        REGISTER["validate"](self.config)
        activation = target.pop("runtime_activation")
        with self.assertRaisesRegex(ValueError, "Team backup requires"):
            REGISTER["validate"](self.config)
        target["runtime_activation"] = activation
        first = source.pop("team_backup")
        second = {**first, "team_id": 8, "source_claim": "clawreef-team-8-shared"}
        third = {**first, "team_id": 9, "user_id": 13, "source_claim": "clawreef-team-9-shared"}
        source["team_backups"] = [first, second, third]
        REGISTER["validate"](self.config)
        _, mounts, env = REGISTER["app_materials"](self.config, "source")
        root = next(item["value"] for item in env if item["name"] == "SYSTEM_BACKUP_TRIAL_TEAM_WORKSPACE_SOURCE_ROOT")
        self.assertEqual(
            [(m["mountPath"], m["subPath"], m["readOnly"]) for m in mounts if m["name"] == "trial-team-source"],
            [(f'{root}/{t["team_id"]}', f'teams/user-{t["user_id"]}/team-{t["team_id"]}-shared', True)
             for t in source["team_backups"]],
        )
        specs = REGISTER["registration_manifests"](self.config, "target").split("\n---\n")
        roles = [spec for spec in (json.loads(raw) for raw in specs if raw.lstrip().startswith("{"))
                 if spec["kind"] == "Role" and spec["metadata"]["name"] == "trial-restore-team-bus"]
        self.assertEqual({r["metadata"]["namespace"]: r["rules"][0]["resourceNames"] for r in roles}, {
            target["namespace"] + "-user-12": ["clawreef-team-7-bus", "clawreef-team-8-bus"],
            target["namespace"] + "-user-13": ["clawreef-team-9-bus"],
        })
        buses = [item["metadata"]["name"] for item in REGISTER["placeholders"](self.config, "target")["items"] if "labels" in item["metadata"]]
        self.assertEqual(buses, ["clawreef-team-7-bus", "clawreef-team-8-bus", "clawreef-team-9-bus"])
        for invalid in ([first, first], [first, {**second, "snapshot_claim_uid": first["stop_operation_id"]}], [first] * 5):
            source["team_backups"] = invalid
            with self.assertRaises(ValueError):
                REGISTER["validate"](self.config)

    def test_lite_site_uses_one_read_only_source_snapshot(self):
        source, target = self.config["source"], self.config["target"]
        source["workspace_claim"] = "lite-site-snapshot"
        source["lite_site_snapshot_uid"] = "77777777-8888-4999-8aaa-bbbbbbbbbbbc"
        target["workspace_storage_class"] = target["instance_storage_class"]
        target["runtime_activation"] = {
            "deployment": "clawmanager", "container": "app", "enable_runtime_pools": True,
            "uid": "77777777-8888-4999-8aaa-bbbbbbbbbbbd",
        }
        REGISTER["validate"](self.config)
        volumes, mounts, env = REGISTER["app_materials"](self.config, "source")
        snapshot, = [volume for volume in volumes if volume["name"] == "trial-lite-source"]
        self.assertEqual(snapshot["persistentVolumeClaim"], {"claimName": "lite-site-snapshot", "readOnly": True})
        mount, = [item for item in mounts if item["name"] == "trial-lite-source"]
        self.assertTrue(mount["readOnly"])
        self.assertNotIn("subPath", mount)
        self.assertIn({"name": "SYSTEM_BACKUP_TRIAL_LITE_SITE_SOURCE_ROOT", "value": mount["mountPath"]}, env)
        _, mounts, env = REGISTER["app_materials"](self.config, "target")
        self.assertIn({"name": "SYSTEM_BACKUP_TRIAL_WORKSPACE_FILES_TARGET_ROOT",
                       "value": REGISTER["RUNTIME_WORKSPACE_TARGET_ROOT"]}, env)
        self.assertNotIn("trial-lite-source", {item["name"] for item in mounts})
        observed = self.deployment("target")
        observed["metadata"]["uid"] = target["runtime_activation"]["uid"]
        security = {"fsGroup": target["prepare"]["volume_group"], "fsGroupChangePolicy": "Always"}
        observed["spec"]["template"]["spec"]["securityContext"] = security
        policy_path = "/spec/template/spec/securityContext/fsGroupChangePolicy"
        self.assertIn({"op": "add", "path": policy_path, "value": "OnRootMismatch"},
                      REGISTER["app_patch"](self.config, "target", observed, "app"))
        security["fsGroupChangePolicy"] = "OnRootMismatch"
        self.assertFalse(any(op["path"] == policy_path for op in REGISTER["app_patch"](self.config, "target", observed, "app")))
        source.update(skill_hub_backup=True, ai_gateway_backup=True, resources_backup=True, openclaw_config_backup=True,
                      site_settings_backup=True)
        target.update(skill_hub_claim="skill-packages", team_redis_secret="target-team-redis")
        source["team_backups"] = [
            {"team_id": team_id, "user_id": 12, "source_claim": f"team-{team_id}-share",
             "stop_operation_id": "77777777-8888-4999-8aaa-bbbbbbbbbbbd", "snapshot_at": "2026-12-01T00:00:00Z",
             "snapshot_claim_uid": source["lite_site_snapshot_uid"]}
            for team_id in range(1, 6)
        ]
        REGISTER["validate"](self.config)
        volumes, _, _ = REGISTER["app_materials"](self.config, "source")
        snapshots = [entry["persistentVolumeClaim"] for entry in volumes
                     if entry["name"] in {"trial-lite-source", "trial-team-source"}]
        self.assertEqual(snapshots, [{"claimName": "lite-site-snapshot", "readOnly": True}] * 2)
        source["team_backups"][0]["snapshot_claim_uid"] = "77777777-8888-4999-8aaa-bbbbbbbbbbbd"
        with self.assertRaises(ValueError):
            REGISTER["validate"](self.config)
        source["team_backups"][0]["snapshot_claim_uid"] = source["lite_site_snapshot_uid"]
        target["runtime_activation"]["enable_runtime_pools"] = False
        REGISTER["validate"](self.config)
        source.pop("team_backups")
        target.pop("team_redis_secret")
        target.pop("team_manager_service", None)
        target.pop("runtime_activation")
        with self.assertRaisesRegex(ValueError, "Lite site backup requires"):
            REGISTER["validate"](self.config)

    def test_yaml_like_names_stay_strings(self):
        self.config["source"]["prepare"]["service_account"] = "null"
        self.config["source"]["prepare"]["job_name"] = "true"
        REGISTER["validate"](self.config)
        rendered = REGISTER["registration_manifests"](self.config, "source")
        self.assertIn('name: "true"', rendered)
        self.assertIn('serviceAccountName: "null"', rendered)

    def test_rejects_unresolved_placeholders_and_unsafe_registration(self):
        values = REGISTER["template_inputs"](self.config, "target")
        template = REGISTER["TEMPLATE"].read_text(encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "variables do not match"):
            REGISTER["render_template"](template.replace("MIGRATION_CATALOG_SHA256}", "WRONG_SHA256}"), values, True)
        for path, value in (
            (("migration_catalog_sha256",), "${MIGRATION_CATALOG_SHA256}"),
            (("target", "prepare", "owner_dsn_secret"), "trial-key"),
            (("target", "restore_read_secret"), "trial-target-writer"),
            (("target", "namespace"), "default"),
            (("target", "image"), "registry.example/clawmanager:latest"),
            (("target", "prepare", "server_uuid"), self.config["source"]["prepare"]["server_uuid"]),
            (("source", "prepare", "job_name"), "prepare\n---"),
        ):
            with self.subTest(path=path):
                config = copy.deepcopy(self.config)
                node = config
                for key in path[:-1]:
                    node = node[key]
                node[path[-1]] = value
                with self.assertRaises(ValueError):
                    REGISTER["validate"](config)

    def deployment(self, side):
        placement = self.config[side]
        return {
            "apiVersion": "apps/v1", "kind": "Deployment",
            "metadata": {"name": "clawmanager", "namespace": placement["namespace"],
                         "uid": "77777777-8888-4999-8aaa-bbbbbbbbbbbb", "resourceVersion": "217"},
            "spec": {"template": {"spec": {
                "serviceAccountName": placement["service_account"],
                "containers": [{"name": "sidecar", "image": "sidecar:test"},
                               {"name": "app", "image": placement["image"]}],
            }}},
        }

    def test_app_patch_wires_projected_materials_for_its_side(self):
        for side in ("source", "target"):
            with self.subTest(side=side):
                observed = self.deployment(side)
                patch = REGISTER["app_patch"](self.config, side, observed, "app")
                tests = {op["path"]: op["value"] for op in patch if op["op"] == "test"}
                self.assertEqual(tests["/metadata/resourceVersion"], "217")
                self.assertEqual(tests["/spec/template/spec/containers/1/name"], "app")
                additions = {op["path"].rsplit("/", 1)[-1]: op["value"] for op in patch if op["op"] == "add"}
                volumes = {vol["name"]: vol for vol in additions["volumes"]}
                mounts = {mount["mountPath"]: mount for mount in additions["volumeMounts"]}
                env = {item["name"]: item["value"] for item in additions["env"]}
                root = REGISTER["APP_MATERIALS"]
                prefix = REGISTER["TRIAL_ENV"]
                self.assertTrue(mounts[root + "/archive-read"]["readOnly"])
                self.assertEqual(env[prefix + "ENVIRONMENT_PROFILE_FILE"], root + "/profile/environment.json")
                self.assertEqual(env["SSL_CERT_FILE"], root + "/ca/ca-bundle.crt")
                for vol in volumes.values():
                    if "secret" in vol:
                        self.assertTrue(vol["secret"]["optional"])
                        self.assertNotEqual(vol["secret"]["secretName"], self.config[side]["prepare"]["owner_dsn_secret"])
                self.assertNotIn("subPath", json.dumps(mounts))
                self.assertEqual(env[prefix + "RUNTIME_BACKUP_ID"], "")
                if side == "source":
                    self.assertEqual(env[prefix + "WRITE_DIR"], root + "/archive-write")
                    self.assertFalse(mounts[root + "/archive-write"].get("readOnly", False))
                    self.assertEqual(env[prefix + "RESTORE_DSN_FILE"], "")
                else:
                    self.assertTrue(volumes["trial-app-archive"]["persistentVolumeClaim"]["readOnly"])
                    self.assertNotIn(root + "/archive-write", mounts)
                    self.assertEqual(env[prefix + "SOURCE_DSN_FILE"], "")
                    self.assertEqual(env[prefix + "WORKSPACE_FILES_TARGET_ROOT"], root + "/workspace")
                    self.assertNotEqual(env[prefix + "RESTORE_DSN_FILE"], env[prefix + "RESTORE_READ_DSN_FILE"])

    def test_app_patch_appends_without_echoing_existing_configuration(self):
        observed = self.deployment("source")
        pod = observed["spec"]["template"]["spec"]
        app = pod["containers"][1]
        app["env"] = [{"name": "EXISTING_PASSWORD", "value": "synthetic-must-stay-out-of-patch"}]
        first = REGISTER["app_patch"](self.config, "source", observed, "app")
        self.assertNotIn("synthetic-must-stay-out-of-patch", json.dumps(first))
        self.assertTrue(any(op["path"].endswith("/env/-") for op in first))
        volumes, mounts, env = REGISTER["app_materials"](self.config, "source")
        pod["volumes"], app["volumeMounts"] = volumes, mounts
        app["env"] += [item if item["value"] else {"name": item["name"]} for item in env]
        self.assertTrue(all(op["op"] == "test" for op in REGISTER["app_patch"](self.config, "source", observed, "app")))

    def test_app_patch_rejects_wrong_identity_and_unsafe_target_alias(self):
        for part, key, wrong in (
            ("metadata", "namespace", "default"), ("app", "image", "unverified:latest"),
            ("pod", "automountServiceAccountToken", False), ("pod", "serviceAccountName", "wrong"),
        ):
            with self.subTest(part=part, key=key):
                observed = self.deployment("target")
                pod = observed["spec"]["template"]["spec"]
                {"metadata": observed["metadata"], "pod": pod, "app": pod["containers"][1]}[part][key] = wrong
                with self.assertRaises(ValueError):
                    REGISTER["app_patch"](self.config, "target", observed, "app")
        observed = self.deployment("target")
        pod = observed["spec"]["template"]["spec"]
        pod["volumes"] = [{"name": "alias", "persistentVolumeClaim": {"claimName": self.config["target"]["artifact_claim"]}}]
        pod["containers"][0]["volumeMounts"] = [{"name": "alias", "mountPath": "/alias"}]
        with self.assertRaisesRegex(ValueError, "writable import mount"):
            REGISTER["app_patch"](self.config, "target", observed, "app")
        pod["containers"][0]["volumeMounts"][0]["readOnly"] = True
        pod["containers"][1]["env"] = [{"name": REGISTER["TRIAL_ENV"] + "SOURCE_DSN_FILE", "value": "/private/source-dsn"}]
        with self.assertRaisesRegex(ValueError, "conflicting Deployment env entry"):
            REGISTER["app_patch"](self.config, "target", observed, "app")

    def test_target_delivery_grants_write_access_only_to_the_importer(self):
        observed = self.deployment("target")
        pod = observed["spec"]["template"]["spec"]
        local = self.config["target"]
        with self.assertRaisesRegex(ValueError, "fsGroup"):
            REGISTER["app_patch"](self.config, "target", observed, "app", True)
        pod["securityContext"] = {"fsGroup": local["prepare"]["volume_group"]}
        patch = REGISTER["app_patch"](self.config, "target", observed, "app", True)
        added = {op["path"]: op["value"] for op in patch if op["op"] == "add"}
        template = "/spec/template/spec"
        worker = added[template + "/containers/-"]
        self.assertEqual(worker["command"], ["/usr/local/bin/system-backup-trial-import"])
        self.assertTrue(worker["securityContext"]["runAsNonRoot"])
        self.assertEqual(worker["securityContext"]["capabilities"], {"drop": ["ALL"]})
        self.assertNotIn("KEY_FILE", json.dumps(worker["env"]))
        self.assertNotIn("DSN_FILE", json.dumps(worker["env"]))
        pod["volumes"] = added[template + "/volumes"]
        archive, = [volume for volume in pod["volumes"]
                    if volume.get("persistentVolumeClaim", {}).get("claimName") == local["artifact_claim"]]
        self.assertFalse(archive["persistentVolumeClaim"].get("readOnly", False))
        importer_mount, = [item for item in worker["volumeMounts"] if item["name"] == archive["name"]]
        self.assertFalse(importer_mount.get("readOnly", False))
        app = pod["containers"][1]
        app["volumeMounts"] = added[template + "/containers/1/volumeMounts"]
        app_mount, = [item for item in app["volumeMounts"] if item["name"] == archive["name"]]
        self.assertTrue(app_mount["readOnly"])
        self.assertTrue(all(item.get("readOnly") for item in app["volumeMounts"] if "archive" in item["name"] or "import" in item["name"]))
        app["env"] = added[template + "/containers/1/env"]
        pod["containers"].append(worker)
        self.assertTrue(all(op["op"] == "test" for op in REGISTER["app_patch"](self.config, "target", observed, "app", True)))
        pod["containers"][0]["volumeMounts"] = [{"name": "trial-import-write", "mountPath": "/unsafe"}]
        with self.assertRaisesRegex(ValueError, "another container"):
            REGISTER["app_patch"](self.config, "target", observed, "app", True)

    def test_target_delivery_reuses_the_claim_on_previously_registered_targets(self):
        local = self.config["target"]
        template = "/spec/template/spec"
        for existing_importer in (False, True):
            with self.subTest(existing_importer=existing_importer):
                observed = self.deployment("target")
                pod = observed["spec"]["template"]["spec"]
                pod["securityContext"] = {"fsGroup": local["prepare"]["volume_group"]}
                volumes, mounts, env = REGISTER["app_materials"](self.config, "target")
                pod["volumes"] = volumes
                pod["containers"][1].update(env=env, volumeMounts=mounts)
                if existing_importer:
                    private_volumes, socket_mount, socket_env, worker = REGISTER["artifact_import_materials"](local)
                    volumes.extend(private_volumes)
                    volumes.append({"name": "trial-import-write", "persistentVolumeClaim": {"claimName": local["artifact_claim"]}})
                    mounts.append(socket_mount)
                    env.append(socket_env)
                    pod["containers"].append(worker)
                original = copy.deepcopy(observed)
                patch = REGISTER["app_patch"](self.config, "target", observed, "app", True)
                self.assertEqual(observed, original)
                legacy_volume = next(i for i, v in enumerate(volumes) if v["name"] == "trial-app-archive")
                legacy_mount = next(i for i, m in enumerate(mounts) if m["name"] == "trial-app-archive")
                self.assertIn({"op": "remove", "path": f"{template}/volumes/{legacy_volume}"}, patch)
                self.assertIn({"op": "replace", "path": f"{template}/containers/1/volumeMounts/{legacy_mount}/name",
                               "value": "trial-import-write"}, patch)
                added_archive_volumes = [
                    op["value"] for op in patch if op["op"] == "add" and op["path"] == f"{template}/volumes/-"
                    and op["value"].get("persistentVolumeClaim", {}).get("claimName") == local["artifact_claim"]
                ]
                self.assertEqual(len(added_archive_volumes), 0 if existing_importer else 1)

    def test_registered_hermes_source_has_a_read_only_workspace_and_private_socket(self):
        local = self.config["source"]
        local["workspace_claim"] = "hermes-snapshot"
        local["hermes_history"] = {"image": "registry.example/hermes@sha256:" + "a" * 64,
                                   "script_configmap": "hermes-collector-v1", "user_id": 7,
                                   "instance_id": 13, "run_as_user": 200013}
        REGISTER["validate"](self.config)
        script = REGISTER["hermes_source_script"](local)
        self.assertTrue(script["immutable"])
        self.assertEqual(set(script["data"]), {"history.py"})
        observed = self.deployment("source")
        pod = observed["spec"]["template"]["spec"]
        with self.assertRaisesRegex(ValueError, "fsGroup"):
            REGISTER["app_patch"](self.config, "source", observed, "app")
        pod["securityContext"] = {"fsGroup": local["prepare"]["volume_group"]}
        patch = REGISTER["app_patch"](self.config, "source", observed, "app")
        added = {op["path"]: op["value"] for op in patch if op["op"] == "add"}
        template = "/spec/template/spec"
        worker = added[template + "/containers/-"]
        volumes = {item["name"]: item for item in added[template + "/volumes"]}
        self.assertEqual(worker["image"], local["hermes_history"]["image"])
        self.assertIn("serve-source", worker["args"])
        self.assertEqual(worker["securityContext"]["runAsUser"], 200013)
        self.assertTrue(volumes["trial-hermes-workspace"]["persistentVolumeClaim"]["readOnly"])
        self.assertTrue(any(item["name"] == "trial-hermes-no-token" for item in worker["volumeMounts"]))
        app = pod["containers"][1]
        pod["volumes"] = added[template + "/volumes"]
        app["volumeMounts"] = added[template + "/containers/1/volumeMounts"]
        app["env"] = added[template + "/containers/1/env"]
        pod["containers"].append(worker)
        self.assertTrue(all(item.get("readOnly") for item in app["volumeMounts"] if "hermes" in item["name"]))
        self.assertTrue(all(op["op"] == "test" for op in REGISTER["app_patch"](self.config, "source", observed, "app")))
        pod["containers"][0]["volumeMounts"] = [{"name": "trial-hermes-socket", "mountPath": "/unsafe"}]
        with self.assertRaisesRegex(ValueError, "private collector mounts"):
            REGISTER["app_patch"](self.config, "source", observed, "app")

    def test_combined_hermes_and_workspace_selection_share_one_read_only_pvc(self):
        local = self.config["source"]
        local["workspace_claim"] = "hermes-snapshot"
        local["hermes_history"] = {"image": "registry.example/hermes@sha256:" + "a" * 64,
                                   "script_configmap": "hermes-collector-v1", "user_id": 7,
                                   "instance_id": 13, "run_as_user": 200013}
        local["workspace_files"] = {"user_id": 7, "instance_id": 13, "runtime": "hermes",
                                    "relative_root": "home/projects"}
        REGISTER["validate"](self.config)
        observed = self.deployment("source")
        pod = observed["spec"]["template"]["spec"]
        pod["securityContext"] = {"fsGroup": local["prepare"]["volume_group"]}
        patch = REGISTER["app_patch"](self.config, "source", observed, "app")
        added = {op["path"]: op["value"] for op in patch if op["op"] == "add"}
        template = "/spec/template/spec"
        workspace, = [vol for vol in added[template + "/volumes"]
                      if vol.get("persistentVolumeClaim", {}).get("claimName") == local["workspace_claim"]]
        self.assertTrue(workspace["persistentVolumeClaim"]["readOnly"])
        app_mounts = added[template + "/containers/1/volumeMounts"]
        app_workspace, = [mount for mount in app_mounts if mount["name"] == workspace["name"]]
        self.assertTrue(app_workspace["readOnly"])
        self.assertEqual(app_workspace["subPath"], "hermes/user-7/instance-13/home/projects")
        worker = added[template + "/containers/-"]
        worker_workspace, = [mount for mount in worker["volumeMounts"] if mount["name"] == workspace["name"]]
        self.assertTrue(worker_workspace["readOnly"])
        self.assertEqual(worker_workspace["mountPath"], "/workspaces")
        socket_dir = "/run/clawmanager-trial/hermes-source"
        self.assertEqual(next(m for m in app_mounts if m["name"] == "trial-hermes-socket")["mountPath"], socket_dir)
        self.assertIn(socket_dir + "/history.sock", worker["args"])

        app = pod["containers"][1]
        pod["volumes"] = added[template + "/volumes"]
        app["volumeMounts"] = app_mounts
        app["env"] = added[template + "/containers/1/env"]
        pod["containers"].append(worker)
        self.assertTrue(all(op["op"] == "test" for op in REGISTER["app_patch"](self.config, "source", observed, "app")))
        app_workspace["subPath"] = "hermes/user-7/instance-13/home"
        with self.assertRaisesRegex(ValueError, "private collector mounts"):
            REGISTER["app_patch"](self.config, "source", observed, "app")

    def test_mixed_lite_instances_share_a_volume_but_keep_private_mounts(self):
        source, target = self.config["source"], self.config["target"]
        source["workspace_claim"] = "shared-snapshot"
        self.config["instance_contents"] = [
            {
                "source_workspace_claim": source["workspace_claim"],
                "target_workspace_claim": target["workspace_claim"],
                "hermes_history": {"image": "registry.example/hermes@sha256:" + "a" * 64,
                                   "script_configmap": "hermes-history", "user_id": 7,
                                   "instance_id": instance, "run_as_user": 1000},
                "workspace_files": {"user_id": 7, "instance_id": instance, "runtime": "hermes",
                                    "relative_root": "home/projects"},
            }
            for instance in range(13, 29)
        ]
        REGISTER["validate"](self.config)
        pod = self.deployment("source")["spec"]["template"]["spec"]
        pod["securityContext"] = {"fsGroup": source["prepare"]["volume_group"]}
        volumes, mounts, env, workers = REGISTER["instance_content_materials"](
            self.config, "source", pod, pod["containers"][1], [])
        shared, = [v for v in volumes if "persistentVolumeClaim" in v]
        self.assertTrue(shared["persistentVolumeClaim"]["readOnly"])
        self.assertEqual(len(workers), 16)
        for identity, worker in zip(range(13, 29), workers):
            home = f"hermes/user-7/instance-{identity}/home"
            worker_mount, = [m for m in worker["volumeMounts"] if m["name"] == shared["name"]]
            self.assertEqual(worker_mount["subPath"], home)
            self.assertTrue(worker_mount["readOnly"])
            self.assertIn(home + "/projects", {m.get("subPath") for m in mounts})
            self.assertIn({"name": f"SYSTEM_BACKUP_TRIAL_CONTENT_{identity}_HERMES_HISTORY_SOURCE_SOCKET",
                           "value": f"/run/clawmanager-trial/c-{identity}/history.sock"}, env)
        entry = self.config["instance_contents"][-1]
        self.config["instance_contents"].append({
            **entry, "hermes_history": {**entry["hermes_history"], "instance_id": 29},
            "workspace_files": {**entry["workspace_files"], "instance_id": 29},
        })
        with self.assertRaises(ValueError):
            REGISTER["validate"](self.config)

    def test_workspace_selection_mounts_only_the_registered_subtree(self):
        local = self.config["source"]
        local["workspace_claim"] = "workspace-snapshot"
        local["workspace_files"] = {"user_id": 7, "instance_id": 13, "runtime": "opencode", "relative_root": "home/projects"}
        REGISTER["validate"](self.config)
        observed = self.deployment("source")
        patch = REGISTER["app_patch"](self.config, "source", observed, "app")
        added = {op["path"].rsplit("/", 1)[-1]: op["value"] for op in patch if op["op"] == "add"}
        volume = next(item for item in added["volumes"] if item["name"] == "trial-app-workspace-selection")
        mount = next(item for item in added["volumeMounts"] if item["name"] == volume["name"])
        self.assertEqual(volume["persistentVolumeClaim"], {"claimName": "workspace-snapshot", "readOnly": True})
        self.assertTrue(mount["readOnly"])
        self.assertEqual(mount["subPath"], "opencode/user-7/instance-13/home/projects")
        env = {item["name"]: item["value"] for item in added["env"]}
        self.assertEqual(env[REGISTER["TRIAL_ENV"] + "WORKSPACE_FILES_SELECTION_ROOT"], mount["mountPath"])
        self.assertEqual(env[REGISTER["TRIAL_ENV"] + "WRITE_DIR"], REGISTER["APP_MATERIALS"] + "/archive-write")
        pod = observed["spec"]["template"]["spec"]
        pod["volumes"] = [{"name": "alias", "persistentVolumeClaim": {"claimName": "workspace-snapshot"}}]
        pod["containers"][0]["volumeMounts"] = [{"name": "alias", "mountPath": "/mutable"}]
        with self.assertRaisesRegex(ValueError, "writable snapshot"):
            REGISTER["app_patch"](self.config, "source", observed, "app")
        local["workspace_files"]["relative_root"] = "home/../other"
        with self.assertRaisesRegex(ValueError, "approved relative root"):
            REGISTER["validate"](self.config)

    def test_hermes_pro_mounts_dedicated_claims_and_requires_the_instance_namespace(self):
        source, target = self.config["source"], self.config["target"]
        source["workspace_claim"] = "pro-snapshot"
        source["hermes_history"] = {
            "image": "registry.example/hermes@sha256:" + "a" * 64,
            "script_configmap": "hermes-pro-collector-v1",
            "user_id": 7, "instance_id": 13, "run_as_user": 1000, "pro_source_claim": "original-pro-claim",
        }
        source["workspace_files"] = {"user_id": 7, "instance_id": 13, "runtime": "hermes", "relative_root": "home/workspace"}
        target["namespace"] = "cm-drill-hermes-pro-user-7"
        REGISTER["validate"](self.config)
        for side in ("source", "target"):
            with self.subTest(side=side):
                observed = self.deployment(side)
                pod = observed["spec"]["template"]["spec"]
                pod["securityContext"] = {"fsGroup": self.config[side]["prepare"]["volume_group"]}
                patch = REGISTER["app_patch"](self.config, side, observed, "app")
                added = {op["path"]: op["value"] for op in patch if op["op"] == "add"}
                prefix = "/spec/template/spec"
                worker = added[prefix + "/containers/-"]
                volumes = added[prefix + "/volumes"]
                claim_name = self.config[side]["workspace_claim"]
                volume, = [vol for vol in volumes if vol.get("persistentVolumeClaim", {}).get("claimName") == claim_name]
                mounts = added[prefix + "/containers/1/volumeMounts"]
                app_mount, = [mnt for mnt in mounts if mnt["name"] == volume["name"]]
                worker_mount, = [mnt for mnt in worker["volumeMounts"] if mnt["name"] == volume["name"]]
                self.assertEqual(worker["command"][:2], ["/bin/sh", "-ec"])
                self.assertIn('/usr/local/lib/hermes-agent/venv/bin/python -B /trial-script/history.py "$@"', worker["command"][2])
                self.assertIn('/opt/hermes-agent/.venv/bin/python -B /trial-script/history.py "$@"', worker["command"][2])
                self.assertTrue(worker_mount["mountPath"].endswith("/hermes/user-7/instance-13/home"))
                if side == "source":
                    self.assertTrue(app_mount["readOnly"])
                    self.assertTrue(worker_mount["readOnly"])
                    self.assertEqual(app_mount["subPath"], "workspace")
                else:
                    self.assertEqual(app_mount, worker_mount)
                    self.assertEqual(worker["args"][0], "serve")
                    pod["containers"][0]["volumeMounts"] = [{"name": volume["name"], "mountPath": "/unsafe"}]
                    with self.assertRaisesRegex(ValueError, "Pro workspace to another mount"):
                        REGISTER["app_patch"](self.config, side, observed, "app")
        for field, value in (("namespace", "cm-drill-hermes-pro-user-8"), ("workspace_storage_class", "unrelated")):
            wrong = copy.deepcopy(self.config)
            wrong["target"][field] = value
            with self.assertRaisesRegex(ValueError, "Hermes Pro"):
                REGISTER["validate"](wrong)

    def test_native_pro_mounts_the_dedicated_instance_claim(self):
        template = "/spec/template/spec"
        for runtime in ("opencode", "openclaw", "deepseek-harness"):
            with self.subTest(runtime=runtime):
                config = copy.deepcopy(self.config)
                source, target = config["source"], config["target"]
                source["workspace_claim"] = "pro-snapshot"
                source["native_history"] = {
                    "runtime": runtime, "image": f"registry.example/{runtime}@sha256:" + "a" * 64,
                    "script_configmap": f"{runtime}-pro-history-v1", "user_id": 7, "instance_id": 13,
                    "run_as_user": 1000, "source_project_root": "/config/workspace/project",
                    "target_project_root": "/config/workspace/restored", "pro_source_claim": "original-pro-claim",
                }
                source["workspace_files"] = {"user_id": 7, "instance_id": 13, "runtime": runtime,
                                             "relative_root": "home/workspace"}
                target["namespace"] = "cm-drill-native-pro-user-7"
                REGISTER["validate"](config)
                for side in ("source", "target"):
                    observed = self.deployment(side)
                    observed["metadata"]["namespace"] = config[side]["namespace"]
                    pod = observed["spec"]["template"]["spec"]
                    pod["securityContext"] = {"fsGroup": config[side]["prepare"]["volume_group"]}
                    patch = REGISTER["app_patch"](config, side, observed, "app")
                    added = {op["path"]: op["value"] for op in patch if op["op"] == "add"}
                    claim = config[side]["workspace_claim"]
                    volume, = [v for v in added[template + "/volumes"]
                               if v.get("persistentVolumeClaim", {}).get("claimName") == claim]
                    worker = added[template + "/containers/-"]
                    worker_mount, = [m for m in worker["volumeMounts"] if m["name"] == volume["name"]]
                    app_mount, = [m for m in added[template + "/containers/1/volumeMounts"]
                                  if m["name"] == volume["name"]]
                    base = "/workspaces" if side == "source" else "/run/clawmanager-trial/workspace"
                    self.assertEqual(worker_mount["mountPath"], f"{base}/{runtime}/user-7/instance-13/home")
                    self.assertNotIn("subPath", worker_mount)
                    self.assertEqual(worker_mount.get("readOnly", False), side == "source")
                    self.assertIn(source["native_history"][side + "_project_root"], worker["args"])
                    if side == "source":
                        self.assertTrue(app_mount["readOnly"])
                        self.assertEqual(app_mount["subPath"], "workspace")
                    else:
                        self.assertEqual(app_mount, worker_mount)
                        env = {e["name"].removeprefix(REGISTER["TRIAL_ENV"]): e["value"]
                               for e in added[template + "/containers/1/env"]}
                        self.assertEqual(env["NATIVE_HISTORY_TARGET_ROOT"], base)
                        self.assertEqual(env["WORKSPACE_FILES_TARGET_ROOT"], base)
                        pod["containers"][0]["volumeMounts"] = [{"name": volume["name"], "mountPath": "/unsafe"}]
                        with self.assertRaisesRegex(ValueError, "Pro workspace to another mount"):
                            REGISTER["app_patch"](config, side, observed, "app")
                for field in ("source_project_root", "target_project_root"):
                    wrong = copy.deepcopy(config)
                    wrong["source"]["native_history"][field] = "/config-other/workspace"
                    with self.assertRaisesRegex(ValueError, "Native Pro"):
                        REGISTER["validate"](wrong)

    def test_opencode_history_mounts_only_the_registered_instance_home(self):
        source = self.config["source"]
        source["workspace_claim"] = "opencode-snapshot"
        source["native_history"] = {"runtime": "opencode", "image": "registry.example/opencode@sha256:" + "a" * 64,
                                    "script_configmap": "opencode-history-v1", "user_id": 7, "instance_id": 13,
                                    "run_as_user": 200013, "source_project_root": "/original/projects",
                                    "target_project_root": "/isolated/projects"}
        source["workspace_files"] = {"user_id": 7, "instance_id": 13, "runtime": "opencode", "relative_root": "workspace"}
        REGISTER["validate"](self.config)
        template = "/spec/template/spec"
        native_home = "opencode/user-7/instance-13/home"
        for side, root in (("source", "/workspaces"), ("target", REGISTER["APP_MATERIALS"] + "/workspace")):
            with self.subTest(side=side):
                local = self.config[side]
                script = REGISTER["native_history_script"](self.config, side)
                self.assertEqual(script["metadata"]["namespace"], local["namespace"])
                self.assertTrue(script["immutable"])
                self.assertEqual(set(script["data"]), {"history.py", "system_backup_trial_opencode_store.py"})
                observed = self.deployment(side)
                pod = observed["spec"]["template"]["spec"]
                pod["securityContext"] = {"fsGroup": local["prepare"]["volume_group"]}
                patch = REGISTER["app_patch"](self.config, side, observed, "app")
                added = {op["path"]: op["value"] for op in patch if op["op"] == "add"}
                workspace, = [v for v in added[template + "/volumes"]
                              if v.get("persistentVolumeClaim", {}).get("claimName") == local["workspace_claim"]]
                worker = added[template + "/containers/-"]
                worker_mount, = [m for m in worker["volumeMounts"] if m["name"] == workspace["name"]]
                self.assertIn("serve-workspace-" + side, worker["args"])
                self.assertIn(source["native_history"][side + "_project_root"], worker["args"])
                self.assertEqual(worker_mount["subPath"], native_home)
                self.assertEqual(worker_mount["mountPath"], root + "/" + native_home)
                self.assertEqual(worker_mount.get("readOnly", False), side == "source")
                self.assertEqual(workspace["persistentVolumeClaim"].get("readOnly", False), side == "source")
                self.assertTrue(any(m["name"] == "trial-opencode-no-token" for m in worker["volumeMounts"]))

                app = pod["containers"][1]
                pod["volumes"] = added[template + "/volumes"]
                app["volumeMounts"] = added[template + "/containers/1/volumeMounts"]
                app["env"] = added[template + "/containers/1/env"]
                pod["containers"].append(worker)
                app_mount, = [m for m in app["volumeMounts"] if m["name"] == workspace["name"]]
                env = {e["name"].removeprefix(REGISTER["TRIAL_ENV"]): e["value"] for e in app["env"]}
                socket, = [m for m in app["volumeMounts"] if m["name"] == "trial-opencode-socket"]
                self.assertTrue(socket["readOnly"])
                self.assertEqual(env[f"NATIVE_HISTORY_{side.upper()}_SOCKET"], socket["mountPath"] + "/history.sock")
                if side == "source":
                    self.assertEqual(app_mount["subPath"], "opencode/user-7/instance-13/workspace")
                    self.assertEqual(env["NATIVE_HISTORY_SOURCE_ROOT"], "/original/projects")
                else:
                    self.assertEqual(env["NATIVE_HISTORY_TARGET_ROOT"], root)
                    self.assertEqual(env["WORKSPACE_FILES_TARGET_ROOT"], app_mount["mountPath"])
                self.assertTrue(all(op["op"] == "test" for op in REGISTER["app_patch"](self.config, side, observed, "app")))
                pod["hostNetwork"] = True
                with self.assertRaisesRegex(ValueError, "isolated processes and networking"):
                    REGISTER["app_patch"](self.config, side, observed, "app")

        source["native_history"]["target_project_root"] = "/isolated/../projects"
        with self.assertRaisesRegex(ValueError, "canonical project roots"):
            REGISTER["validate"](self.config)

    def test_openclaw_history_registers_its_worker_and_scoped_mount(self):
        source = self.config["source"]
        source["workspace_claim"] = "openclaw-snapshot"
        source["native_history"] = {"runtime": "openclaw", "image": "registry.example/openclaw@sha256:" + "a" * 64,
                                    "script_configmap": "openclaw-history-v1", "user_id": 7, "instance_id": 42,
                                    "run_as_user": 200042, "source_project_root": "/origin/project",
                                    "target_project_root": "/target/project"}
        source["workspace_files"] = {"user_id": 7, "instance_id": 42, "runtime": "openclaw", "relative_root": "workspace"}
        REGISTER["validate"](self.config)
        template = "/spec/template/spec"
        for side in ("source", "target"):
            with self.subTest(side=side):
                local = self.config[side]
                observed = self.deployment(side)
                pod = observed["spec"]["template"]["spec"]
                pod["securityContext"] = {"fsGroup": local["prepare"]["volume_group"]}
                added = {op["path"]: op["value"] for op in REGISTER["app_patch"](self.config, side, observed, "app") if op["op"] == "add"}
                worker = added[template + "/containers/-"]
                self.assertEqual(worker["name"], "trial-openclaw-history")
                self.assertEqual(worker["args"][0], side)
                self.assertIn("/usr/local/lib/node_modules/openclaw/openclaw.mjs", worker["args"])
                workspace = next(v for v in added[template + "/volumes"] if v.get("persistentVolumeClaim", {}).get("claimName") == local["workspace_claim"])
                mount, = [m for m in worker["volumeMounts"] if m["name"] == workspace["name"]]
                self.assertEqual(mount["subPath"], "openclaw/user-7/instance-42/home")
                self.assertEqual(mount.get("readOnly", False), side == "source")
                app_mounts = added[template + "/containers/1/volumeMounts"]
                self.assertIn({"name": "trial-openclaw-socket", "mountPath": "/run/clawmanager-trial/openclaw", "readOnly": True}, app_mounts)
                mount_path = next(m["mountPath"] for m in app_mounts if m["name"] == workspace["name"])
                self.assertTrue(mount["mountPath"].startswith(mount_path + "/") if side == "target" else mount["mountPath"].startswith("/workspaces/"))
                if side == "target":
                    self.assertEqual(mount_path, "/run/clawmanager-trial/workspace")
                    env = {e["name"].removeprefix(REGISTER["TRIAL_ENV"]): e["value"]
                           for e in added[template + "/containers/1/env"]}
                    self.assertEqual(env["WORKSPACE_FILES_TARGET_ROOT"], mount_path)
                    self.assertEqual(env["NATIVE_HISTORY_TARGET_ROOT"], mount_path)
                    self.assertEqual(worker["args"][worker["args"].index("--storage-root") + 1], mount_path)
                script = REGISTER["native_history_script"](self.config, side)
                self.assertTrue(script["immutable"])
                self.assertIn("class OpenClawHistory", script["data"]["history.py"])
                self.assertIn("system-backup-trial-openclaw-history.mjs", script["data"])

    def test_workspace_only_uses_the_real_mount_for_openclaw_and_deepseek(self):
        source = self.config["source"]
        for runtime in ("openclaw", "deepseek-harness"):
            with self.subTest(runtime=runtime):
                source["workspace_claim"] = runtime + "-snapshot"
                source["workspace_files"] = {"user_id": 7, "instance_id": 42, "runtime": runtime, "relative_root": "workspace"}
                observed = self.deployment("target")
                patch = REGISTER["app_patch"](self.config, "target", observed, "app")
                added = {op["path"]: op["value"] for op in patch if op["op"] == "add"}
                app = "/spec/template/spec/containers/1"
                workspace = next(m for m in added[app + "/volumeMounts"] if m["name"] == "trial-app-workspace")
                self.assertEqual(workspace["mountPath"], "/run/clawmanager-trial/workspace")
                env = {e["name"].removeprefix(REGISTER["TRIAL_ENV"]): e["value"] for e in added[app + "/env"]}
                self.assertEqual(env["WORKSPACE_FILES_TARGET_ROOT"], workspace["mountPath"])

    def test_deepseek_history_registers_source_and_target_worker(self):
        source = self.config["source"]
        source["workspace_claim"] = "deepseek-snapshot"
        source["native_history"] = {"runtime": "deepseek-harness", "image": "registry.example/deepseek@sha256:" + "a" * 64,
                                    "script_configmap": "deepseek-history-v1", "user_id": 7, "instance_id": 42,
                                    "run_as_user": 200042, "source_project_root": "/origin/project",
                                    "target_project_root": "/target/project"}
        source["workspace_files"] = {"user_id": 7, "instance_id": 42, "runtime": "deepseek-harness", "relative_root": "workspace"}
        REGISTER["validate"](self.config)
        for side in ("source", "target"):
            with self.subTest(side=side):
                local = self.config[side]
                observed = self.deployment(side)
                observed["spec"]["template"]["spec"]["securityContext"] = {"fsGroup": local["prepare"]["volume_group"]}
                patch = REGISTER["app_patch"](self.config, side, observed, "app")
                worker, = [op["value"] for op in patch if op["path"] == "/spec/template/spec/containers/-"]
                self.assertEqual(worker["name"], "trial-deepseek-harness-history")
                self.assertEqual(worker["args"][0], side)
                self.assertIn("/usr/local/lib/node_modules/@deepseek-ai/dsh/package.json", worker["args"])
                self.assertIn("/run/clawmanager-trial/deepseek-harness/history.sock", worker["args"])
                mount, = [m for m in worker["volumeMounts"] if "subPath" in m]
                self.assertEqual(mount["subPath"], "deepseek-harness/user-7/instance-42/home")
                self.assertEqual(mount.get("readOnly", False), side == "source")
                if side == "target":
                    workspace_root = "/run/clawmanager-trial/workspace"
                    self.assertEqual(mount["mountPath"], workspace_root + "/" + mount["subPath"])
                    self.assertEqual(worker["args"][worker["args"].index("--storage-root") + 1], workspace_root)
                    app = "/spec/template/spec/containers/1"
                    added = {op["path"]: op["value"] for op in patch if op["op"] == "add"}
                    workspace = next(m for m in added[app + "/volumeMounts"] if m["name"] == "trial-app-workspace")
                    self.assertEqual(workspace["mountPath"], workspace_root)
                    env = {e["name"].removeprefix(REGISTER["TRIAL_ENV"]): e["value"] for e in added[app + "/env"]}
                    self.assertEqual(env["WORKSPACE_FILES_TARGET_ROOT"], workspace_root)
                    self.assertEqual(env["NATIVE_HISTORY_TARGET_ROOT"], workspace_root)
                script = REGISTER["native_history_script"](self.config, side)
                self.assertTrue(script["immutable"])
                self.assertIn("class DeepSeekHistory", script["data"]["history.py"])
                self.assertIn("system-backup-trial-deepseek-history.mjs", script["data"])


if __name__ == "__main__":
    unittest.main()
