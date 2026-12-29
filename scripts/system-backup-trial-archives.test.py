import json
import pathlib
import runpy
import unittest

inventory = runpy.run_path(str(pathlib.Path(__file__).with_name("system-backup-trial-archives.py")))["inventory"]


class ArchiveTest(unittest.TestCase):
    def setUp(self):
        self.backup = "a" * 32
        self.rows = [("cm_drill_trial_old", "1024"), (self.backup, "b" * 64)]
        volumes = [{"name": "trial-app-profile", "configMap": {"name": "current"}},
                   {"name": "active", "persistentVolumeClaim": {"claimName": "current-workspace"}}]
        self.app = {"metadata": {"uid": "deploy"}, "spec": {"template": {"spec": {"volumes": volumes}}}}
        target = dict(runtime_activation={"uid": "deploy"}, namespace="dst", artifact_claim="shared",
                      cluster="test", workspace_claim="work", skill_hub_claim="skills")
        self.plan = dict(Job="rotation", CurrentProfile="old", Database="cm_drill_trial_old",
                         Backup=self.backup, Run="c" * 64, Claims={"work": "work", "skills": "skills"})
        values = {"operation": "archive-and-reprepare", "deployment-uid": "deploy",
                  "environment-revision": "old", "restore-run": self.plan["Run"], "backup": self.backup}
        annotations = {"clawmanager.io/trial-" + key: v for key, v in values.items()}
        self.job = dict(status=dict(conditions=[dict(type="Complete", status="True")],
                                    completionTime="2026-01-01T00:00:00Z"),
                        spec=dict(template=dict(metadata=dict(annotations=annotations))))
        self.target = target
        self.state = "detached"

    def get(self, namespace, kind, name):
        if kind == "deploy":
            return self.app
        if kind == "configmap":
            data = {"plan.json": json.dumps(self.plan)} if name == "rotation" else {
                "environment.json": json.dumps(dict(revision=name, side="target", target=self.target))}
            return dict(immutable=True, data=data)
        if kind == "job":
            return self.job
        if kind == "pvc":
            return dict(metadata=dict(uid=name), status=dict(phase="Bound"), spec=dict(volumeName=name))
        self.assertEqual((namespace, kind), ("longhorn-system", "volumes.longhorn.io"))
        return dict(metadata={}, status=dict(state=self.state, actualSize="2048"))

    def record(self):
        return inventory("dst", "cm", ["rotation"], self.rows, self.get)["items"][0]

    def test_digest_and_usage(self):
        item = self.record()
        self.assertEqual(item["ciphertext_sha256"], "b" * 64)
        self.assertEqual(item["workspace_bytes"] + item["skills_bytes"], 4096)
        self.assertEqual(item["database_bytes"], 1024)
        self.rows.append((self.backup, "d" * 64))
        self.assertNotIn("ciphertext_sha256", self.record())

    def test_cleanup_binding(self):
        import copy
        cleanup = runpy.run_path(str(pathlib.Path(__file__).with_name(
            "system-backup-trial-archives.py")))["cleanup_binding"]
        item = self.record()
        run = self.plan["Run"]
        request = {**item, "archive_revision": "old", "revision": "current", "operation": "cleanup-archive"}
        self.target["runtime_activation"]["container"] = "cm"
        env = [dict(name="SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED", value="true")]
        self.app["spec"]["template"]["spec"]["containers"] = [dict(name="cm", env=env)]
        stamps = {"operation": "cleanup-archive", "deployment-uid": "deploy", "environment-revision": "current",
                  "restore-run": run, "backup": self.backup, "digest": item["ciphertext_sha256"],
                  "archived-ms": str(item["archived_ms"]), "rotation": "rotation",
                  "rotation-uid": "old-job", "current-rotation": "latest", "current-rotation-uid": "new-job",
                  "workspace-pv": "work", "workspace-pv-uid": "work-pv",
                  "skills-pv": "skills", "skills-pv-uid": "skills-pv"}
        self.job["metadata"] = dict(uid="old-job")
        self.job["spec"]["template"]["spec"] = dict(containers=[
            dict(env=[dict(name="SYSTEM_BACKUP_TRIAL_RESTORE_UUID", value="server")])])
        annotations = {"clawmanager.io/trial-" + k: v for k, v in stamps.items()}
        worker = dict(image="test/cm@sha256:" + "1" * 64, env=[
            dict(name="SYSTEM_BACKUP_TRIAL_CONFIRM_CLEANUP_RUN", value=run)])
        template = dict(metadata=dict(annotations=annotations), spec=dict(restartPolicy="Never", containers=[worker]))
        job = dict(metadata=dict(name="cleanup", namespace="dst", uid="job", annotations={"clawmanager.io/cleanup-stage": "waiting"}),
                   spec=dict(template=template, suspend=True, backoffLimit=0, activeDeadlineSeconds=300))

        self.rows.append(("cm_drill_trial_new", "256"))
        policy = "Delete"

        def get(ns, kind, name):
            if kind == "pv":
                return dict(metadata=dict(uid=name + "-pv"), spec=dict(persistentVolumeReclaimPolicy=policy,
                            claimRef=dict(name=name, namespace=ns, uid=name),
                            csi=dict(driver="driver.longhorn.io", volumeHandle=name)))
            if kind == "job" and name == "cleanup":
                return job
            if kind == "job" and name == "latest":
                newer = copy.deepcopy(self.job)
                newer["metadata"]["uid"] = "new-job"
                newer["status"]["completionTime"] = "2026-01-02T00:00:00Z"
                newer["spec"]["template"]["metadata"]["annotations"].update({
                    "clawmanager.io/trial-restore-run": "e" * 64,
                    "clawmanager.io/trial-environment-revision": "other"})
                return newer
            if kind == "configmap" and name == "latest":
                plan = dict(self.plan, Database="cm_drill_trial_new", NextDatabase="cm_drill_trial_current",
                            ManagementDatabase="control", Job="latest", CurrentProfile="other", Run="e" * 64,
                            Claims={"work2": "work2", "skills2": "skills2"})
                return dict(immutable=True, data={"plan.json": json.dumps(plan)})
            if kind == "configmap" and name == "other":
                target = dict(self.target, workspace_claim="work2", skill_hub_claim="skills2")
                profile = dict(revision="other", side="target", target=target)
                return dict(immutable=True, data={"environment.json": json.dumps(profile)})
            return self.get(ns, kind, name)

        def register(jobs=("rotation", "latest")):
            return cleanup("dst", "cm", jobs, self.rows, request, "cleanup", get)

        policy = "Retain"
        with self.assertRaisesRegex(ValueError, "disposable"):
            register()
        policy = "Delete"
        inspect = runpy.run_path(str(pathlib.Path(__file__).with_name(
            "system-backup-trial-archives.py")))["inspect_cleanup"]

        def observe(lookup, server="server"):
            return inspect("dst", "cm", ["rotation"], "cleanup", [(server, "control")], get, lookup)
        state = observe(lambda ns, kind, name: None)
        self.assertEqual((state["workspace"], state["skills"], state["database"]), ("removed", "removed", "not_visible"))
        with self.assertRaises(ValueError):
            observe(get, "another-server")
        self.assertEqual(observe(lambda ns, kind, name: dict(metadata=dict(uid="new")))["workspace"], "replaced")
        self.assertEqual(observe(lambda ns, kind, name: None if kind == "pvc" else get(ns, kind, name))["skills"], "partial")
        image = "test/cm@sha256:" + "1" * 64
        draft = cleanup("dst", "cm", ["rotation", "latest"], self.rows, request, "cleanup", get,
                        draft=(image, "archive-worker", "archive-db"))
        self.assertTrue(draft["spec"]["suspend"])
        self.assertEqual(draft["spec"]["template"]["metadata"]["annotations"], annotations)
        self.assertEqual(draft["spec"]["template"]["spec"]["containers"][0]["image"], image)
        self.assertEqual(register()["job"], {"uid": "job", "name": "cleanup"})
        with self.assertRaises(ValueError):
            register(["rotation"])
        job["spec"]["suspend"] = False
        with self.assertRaises(ValueError):
            register()
        job["spec"]["suspend"] = True
        annotations["clawmanager.io/trial-rotation"] = "foreign"
        with self.assertRaises(ValueError):
            register()
        annotations["clawmanager.io/trial-rotation"] = "rotation"
        env.append(dict(name="SYSTEM_BACKUP_TRIAL_ARCHIVE_RESUME", value=json.dumps({"restore_run_id": run})))
        with self.assertRaises(ValueError):
            register()

    def test_incomplete(self):
        self.job["status"]["conditions"].clear()
        with self.assertRaises(ValueError):
            self.record()

    def test_replaced_or_active(self):
        self.plan["Claims"]["work"] = "replaced"
        with self.assertRaises(ValueError):
            self.record()
        self.plan["Claims"]["work"] = "work"
        self.state = "attached"
        with self.assertRaises(ValueError):
            self.record()
        self.state = "detached"
        self.target["workspace_claim"] = "current-workspace"
        with self.assertRaises(ValueError):
            self.record()

    def test_wrong_restore(self):
        self.plan["Run"] = "f" * 64
        with self.assertRaises(ValueError):
            self.record()


if __name__ == "__main__":
    unittest.main()
