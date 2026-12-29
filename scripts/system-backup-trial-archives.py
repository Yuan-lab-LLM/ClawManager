#!/usr/bin/env python3
"""Build a read-only archive index from completed rotation Jobs and MySQL inventory."""
import argparse
import datetime
import json
import re
import subprocess
import sys
import time

# Run against the management DB using a platform account with schema visibility.
QUERY = """SELECT table_schema, SUM(data_length + index_length)
FROM information_schema.tables WHERE table_schema LIKE 'cm_drill_trial_%'
GROUP BY table_schema
UNION ALL
SELECT summary->>'$.backup_id', summary->>'$.ciphertext_sha256'
FROM trial_backup_history WHERE summary->>'$.kind'='restore'
AND summary->>'$.status'='succeeded';"""


def resource(namespace, kind, name):
    if not re.fullmatch(r"[a-z0-9][a-z0-9.-]*", name):
        raise ValueError("Invalid resource name")
    return json.loads(subprocess.check_output(
        ["kubectl", "-n", namespace, "get", kind, name, "-o", "json"], timeout=30))


def require(ok, message):
    if not ok:
        raise ValueError(message)


def inventory(namespace, deployment, jobs, rows, get=resource):
    sizes, digests = {}, {}
    for key, value in rows:
        if re.fullmatch(r"cm_drill_trial_[a-z0-9_]+", key):
            sizes[key] = int(value)
        elif re.fullmatch("[a-f0-9]{32}", key) and re.fullmatch("[a-f0-9]{64}", value):
            digests.setdefault(key, set()).add(value)
    app = get(namespace, "deploy", deployment)
    uid = app["metadata"]["uid"]
    volumes = app["spec"]["template"]["spec"]["volumes"]
    mounted = {v["persistentVolumeClaim"]["claimName"] for v in volumes if "persistentVolumeClaim" in v}

    def config(name, key):
        cm = get(namespace, "configmap", name)
        require(cm.get("immutable"), "Expected immutable " + name)
        return json.loads(cm["data"][key])

    current = next(v["configMap"]["name"] for v in volumes if v["name"] == "trial-app-profile")
    profile = config(current, "environment.json")
    active = profile["target"]
    require(profile["side"] == "target" and active["namespace"] == namespace
            and active["runtime_activation"]["uid"] == uid, "Wrong current target")
    seen, items = set(), []
    for name in jobs:
        job = get(namespace, "job", name)
        require(any(c["type"] == "Complete" and c["status"] == "True"
                    for c in job["status"]["conditions"]), "Incomplete " + name)
        plan = config(name, "plan.json")
        old = config(plan["CurrentProfile"], "environment.json")
        target = old["target"]
        annotations = job["spec"]["template"]["metadata"]["annotations"]
        stamps = {"operation": "archive-and-reprepare", "deployment-uid": uid,
                  "environment-revision": old["revision"], "restore-run": plan["Run"],
                  "backup": plan["Backup"]}
        require(plan["Job"] == name and old["side"] == "target" and old["revision"] != profile["revision"]
                and target["runtime_activation"]["uid"] == uid and target["namespace"] == namespace
                and target["artifact_claim"] == active["artifact_claim"] and target["cluster"] == active["cluster"]
                and all(annotations.get("clawmanager.io/trial-" + k) == v for k, v in stamps.items()),
                "Archive identity mismatch for " + name)
        when = datetime.datetime.fromisoformat(job["status"]["completionTime"].replace("Z", "+00:00"))
        item = dict(revision=old["revision"], backup_id=plan["Backup"], restore_run_id=plan["Run"],
                    archived_ms=int(when.timestamp() * 1000), database_bytes=sizes[plan["Database"]])
        matches = digests.get(plan["Backup"], set())
        if len(matches) == 1:
            item["ciphertext_sha256"] = next(iter(matches))
        for key, field in (("workspace_claim", "workspace_bytes"), ("skill_hub_claim", "skills_bytes")):
            claim = target[key]
            pvc = get(namespace, "pvc", claim)
            require(claim not in mounted and claim not in seen and not pvc["metadata"].get("deletionTimestamp")
                    and pvc["metadata"]["uid"] == plan["Claims"][claim] and pvc["status"]["phase"] == "Bound",
                    "Invalid archived claim " + claim)
            seen.add(claim)
            volume = get("longhorn-system", "volumes.longhorn.io", pvc["spec"]["volumeName"])
            require(volume["status"]["state"] == "detached", "Volume still in use " + claim)
            item[field] = int(volume["status"]["actualSize"])
        items.append(item)
    return dict(namespace=namespace, deployment_uid=uid, artifact_claim=active["artifact_claim"],
                captured_ms=int(time.time() * 1000), items=items)


def optional_resource(namespace, kind, name):
    """Only an explicit NotFound is absence. Propagate RBAC and transport errors."""
    require(re.fullmatch(r"[a-z0-9][a-z0-9.-]*", name), "Invalid resource name")
    data = subprocess.check_output(["kubectl", "-n", namespace, "get", kind, name,
                                    "--ignore-not-found", "-o", "json"], timeout=30)
    return json.loads(data) if data.strip() else None


def archive_storage(namespace, rotation, run, get=resource):
    """Use the original immutable plan, never mutable claim names from the browser."""
    config = get(namespace, "configmap", rotation)
    require(config.get("immutable"), "Expected immutable rotation")
    plan = json.loads(config["data"]["plan.json"])
    require(plan["Job"] == rotation and plan["Run"] == run, "Rotation changed")
    source = get(namespace, "configmap", plan["CurrentProfile"])
    require(source.get("immutable"), "Expected immutable archived profile")
    profile = json.loads(source["data"]["environment.json"])
    target = profile["target"]
    require(profile["side"] == "target" and target["namespace"] == namespace
            and len({target["workspace_claim"], target["skill_hub_claim"], target["artifact_claim"]}) == 3,
            "Invalid archived placement")
    return plan, target


def disposable_volumes(namespace, rotation, run, get=resource):
    plan, target = archive_storage(namespace, rotation, run, get)
    stamps = {}
    for key, label in (("workspace_claim", "workspace"), ("skill_hub_claim", "skills")):
        name = target[key]
        claim = get(namespace, "pvc", name)
        pv_name = claim["spec"]["volumeName"]
        pv = get(namespace, "pv", pv_name)
        spec = pv["spec"]
        ref = spec["claimRef"]
        require(not claim["metadata"].get("deletionTimestamp") and not pv["metadata"].get("deletionTimestamp")
                and ref["name"] == name and ref["namespace"] == namespace
                and ref["uid"] == plan["Claims"][name] == claim["metadata"]["uid"]
                and spec["csi"]["driver"] == "driver.longhorn.io" and spec["csi"]["volumeHandle"] == pv_name
                and spec["persistentVolumeReclaimPolicy"] == "Delete",
                "Expected a uniquely bound disposable Longhorn volume for " + name)
        stamps[label + "-pv"] = pv_name
        stamps[label + "-pv-uid"] = pv["metadata"]["uid"]
    return stamps


def inspect_cleanup(namespace, deployment, rotations, cleanup_job, rows, get=resource, lookup=optional_resource):
    """Reconcile without attempting to continue an interrupted Job."""
    app = get(namespace, "deploy", deployment)
    job = get(namespace, "job", cleanup_job)
    annotations = job["spec"]["template"]["metadata"]["annotations"]
    prefix = "clawmanager.io/trial-"
    rotation = annotations[prefix + "rotation"]
    require(rotation in rotations and annotations[prefix + "operation"] == "cleanup-archive"
            and annotations[prefix + "deployment-uid"] == app["metadata"]["uid"],
            "Unexpected cleanup job")
    run = annotations[prefix + "restore-run"]
    plan, target = archive_storage(namespace, rotation, run, get)
    historical = get(namespace, "job", rotation)
    require(historical["metadata"]["uid"] == annotations[prefix + "rotation-uid"]
            and target["runtime_activation"]["uid"] == app["metadata"]["uid"]
            and plan["Backup"] == annotations[prefix + "backup"], "Archive identity changed")
    expected = next(v["value"] for v in historical["spec"]["template"]["spec"]["containers"][0]["env"]
                    if v["name"] == "SYSTEM_BACKUP_TRIAL_RESTORE_UUID")
    schemas = list(rows)
    require(schemas and all(server == expected for server, _ in schemas), "Unexpected MySQL server")
    report = dict(stage=job["metadata"]["annotations"]["clawmanager.io/cleanup-stage"],
                  restore_run_id=run, job_uid=job["metadata"]["uid"],
                  database="present" if any(name == plan["Database"] for _, name in schemas) else "not_visible")
    for key, label in (("workspace_claim", "workspace"), ("skill_hub_claim", "skills")):
        name = target[key]
        pv_name = annotations[prefix + label + "-pv"]
        claim = lookup(namespace, "pvc", name)
        pv = lookup(namespace, "pv", pv_name)
        volume = lookup("longhorn-system", "volumes.longhorn.io", pv_name)
        if ((claim and (claim["metadata"]["uid"] != plan["Claims"][name]
                        or claim["spec"]["volumeName"] != pv_name))
                or (pv and pv["metadata"]["uid"] != annotations[prefix + label + "-pv-uid"])):
            report[label] = "replaced"
        elif not claim and not pv and not volume:
            report[label] = "removed"
        elif any(obj and obj["metadata"].get("deletionTimestamp") for obj in (claim, pv, volume)):
            report[label] = "terminating"
        elif not claim or not pv or not volume:
            report[label] = "partial"
        else:
            report[label] = "present"
    return report


def cleanup_template(namespace, deployment, job_name, stamps, worker_image, account, secret):
    """Generate a suspended Job only. No authority changes and no API writes."""
    for name in (job_name, account, secret):
        require(name and re.fullmatch("[a-z0-9][a-z0-9-]{0,61}[a-z0-9]", name), "Invalid Job configuration")
    require(re.fullmatch(r"[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}", worker_image),
            "Worker requires an immutable image")
    env = [dict(name="SYSTEM_BACKUP_TRIAL_RESTORE_NAMESPACE", value=namespace),
           dict(name="SYSTEM_BACKUP_TRIAL_CLEANUP_DEPLOYMENT", value=deployment),
           dict(name="SYSTEM_BACKUP_TRIAL_CONFIRM_CLEANUP_RUN", value=stamps["restore-run"]),
           dict(name="SYSTEM_BACKUP_TRIAL_CLEANUP_DSN_FILE", value="/cleanup/db/dsn")]
    for name, label in (("JOB_NAME", "job-name"), ("JOB_UID", "controller-uid")):
        path = "metadata.labels['batch.kubernetes.io/" + label + "']"
        env.append(dict(name=name, valueFrom=dict(fieldRef=dict(fieldPath=path))))
    worker = dict(name="cleanup", image=worker_image, env=env,
                  command=["/usr/local/bin/system-backup-trial-cleanup"], args=["--execute"],
                  securityContext=dict(allowPrivilegeEscalation=False, readOnlyRootFilesystem=True,
                                       capabilities=dict(drop=["ALL"])),
                  volumeMounts=[dict(name="db", mountPath="/cleanup/db", readOnly=True)])
    pod = dict(serviceAccountName=account, restartPolicy="Never", containers=[worker],
               securityContext=dict(runAsNonRoot=True, runAsUser=65532, runAsGroup=65532, fsGroup=65532,
                                    seccompProfile=dict(type="RuntimeDefault")),
               volumes=[dict(name="db", secret=dict(secretName=secret, defaultMode=0o440,
                             items=[dict(key="dsn", path="dsn")]))])
    template = dict(metadata=dict(annotations={"clawmanager.io/trial-" + k: v for k, v in stamps.items()}),
                    spec=pod)
    return dict(apiVersion="batch/v1", kind="Job",
                metadata=dict(name=job_name, namespace=namespace,
                              annotations={"clawmanager.io/cleanup-stage": "waiting"}),
                spec=dict(suspend=True, backoffLimit=0, completions=1, parallelism=1,
                          activeDeadlineSeconds=600, template=template))


def cleanup_binding(namespace, deployment, jobs, rows, request, cleanup_job, get=resource, draft=None):
    """Validate a proposed platform binding. This command only reads resources."""
    index = inventory(namespace, deployment, jobs, rows, get)
    run = request["restore_run_id"]
    require(request["operation"] == "cleanup-archive" and re.fullmatch("[a-f0-9]{64}", run),
            "Invalid cleanup request")
    matches = [(name, item) for name, item in zip(jobs, index["items"]) if item["restore_run_id"] == run]
    require(len(matches) == 1, "Expected one matching rotation")
    rotation, item = matches[0]
    require(item["archived_ms"] < max(row["archived_ms"] for row in index["items"]),
            "The newest archive is protected")
    require(item["revision"] == request["archive_revision"] and item.get("ciphertext_sha256")
            and all(request[key] == item[key] for key in ("archived_ms", "ciphertext_sha256", "backup_id")),
            "Archive or original backup changed")
    app = get(namespace, "deploy", deployment)
    spec = app["spec"]["template"]["spec"]
    current = next(v["configMap"]["name"] for v in spec["volumes"] if v["name"] == "trial-app-profile")
    cm = get(namespace, "configmap", current)
    profile = json.loads(cm["data"]["environment.json"])
    active = profile["target"]["runtime_activation"]
    require(cm.get("immutable") and profile["revision"] == request["revision"]
            and active["uid"] == index["deployment_uid"] == app["metadata"]["uid"], "Management site changed")
    container = next(c for c in spec["containers"] if c["name"] == active["container"])
    env = {v["name"]: v.get("value") for v in container["env"]}
    require(env.get("SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED") == "true"
            and not env.get("SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID"), "Expected isolated management site")
    if env.get("SYSTEM_BACKUP_TRIAL_ARCHIVE_RESUME"):
        require(json.loads(env["SYSTEM_BACKUP_TRIAL_ARCHIVE_RESUME"])["restore_run_id"] != run,
                "Archive reserved for switching")
    stamps = {"operation": "cleanup-archive", "deployment-uid": active["uid"],
              "environment-revision": profile["revision"], "restore-run": run,
              "backup": item["backup_id"], "digest": item["ciphertext_sha256"],
              "archived-ms": str(item["archived_ms"]), "rotation": rotation}
    latest = max(zip(jobs, index["items"]), key=lambda pair: pair[1]["archived_ms"])[0]
    latest_plan, _ = archive_storage(namespace, latest, next(row["restore_run_id"] for name, row
                                                              in zip(jobs, index["items"]) if name == latest), get)
    old_plan, _ = archive_storage(namespace, rotation, run, get)
    require(old_plan["Database"] not in (latest_plan["Database"], latest_plan["NextDatabase"],
                                         latest_plan["ManagementDatabase"]), "Database still in use")
    stamps.update(disposable_volumes(namespace, rotation, run, get))
    stamps["rotation-uid"] = get(namespace, "job", rotation)["metadata"]["uid"]
    stamps["current-rotation"] = latest
    stamps["current-rotation-uid"] = get(namespace, "job", latest)["metadata"]["uid"]
    if draft:
        return cleanup_template(namespace, deployment, cleanup_job, stamps, *draft)
    job = get(namespace, "job", cleanup_job)
    meta, spec, status = job["metadata"], job["spec"], job.get("status", {})
    require(meta["name"] == cleanup_job and meta["namespace"] == namespace and not meta.get("deletionTimestamp")
            and spec.get("suspend") is True and spec.get("backoffLimit") == 0
            and spec.get("completions", 1) == spec.get("parallelism", 1) == 1
            and spec.get("activeDeadlineSeconds", 0) > 0
            and not any(status.get(k) for k in ("startTime", "active", "succeeded", "failed", "terminating")),
            "Expected an unused suspended cleanup Job")
    template = spec["template"]
    pod = template["spec"]
    worker, = pod["containers"]
    require(pod["restartPolicy"] == "Never" and not pod.get("initContainers")
            and re.fullmatch(r"[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}", worker["image"])
            and [v.get("value") for v in worker["env"]
                 if v["name"] == "SYSTEM_BACKUP_TRIAL_CONFIRM_CLEANUP_RUN"] == [run],
            "Cleanup worker does not match this archive")
    require(meta.get("annotations", {}).get("clawmanager.io/cleanup-stage") == "waiting",
            "Cleanup already attempted")
    require(all(template["metadata"]["annotations"].get("clawmanager.io/trial-" + k) == v
                for k, v in stamps.items()), "Cleanup Job binding mismatch")
    return dict(revision=profile["revision"], restore_run_id=run, backup_id=item["backup_id"],
                ciphertext_sha256=item["ciphertext_sha256"], archived_ms=item["archived_ms"],
                job=dict(name=cleanup_job, uid=meta["uid"]))


if __name__ == "__main__":
    if sys.argv[1:] == ["--inspect-query"]:
        print("SELECT @@server_uuid, schema_name FROM information_schema.schemata;")
        sys.exit(0)
    if sys.argv[1:] == ["--query"]:
        print(QUERY)
        sys.exit(0)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("namespace")
    parser.add_argument("deployment")
    parser.add_argument("jobs", nargs="+")
    parser.add_argument("--cleanup-request", type=argparse.FileType("r", encoding="utf-8"))
    parser.add_argument("--cleanup-job")
    parser.add_argument("--draft", nargs=3, metavar=("WORKER_IMAGE", "SERVICE_ACCOUNT", "DATABASE_SECRET"))
    args = parser.parse_args()
    if args.draft and not args.cleanup_request:
        parser.error("--draft requires --cleanup-request and --cleanup-job")
    if bool(args.cleanup_request) and not args.cleanup_job:
        parser.error("--cleanup-request requires --cleanup-job")
    rows = (line.split() for line in sys.stdin)
    if args.cleanup_job and not args.cleanup_request:
        print(json.dumps(inspect_cleanup(args.namespace, args.deployment, args.jobs, args.cleanup_job, rows)))
    elif args.cleanup_request:
        print(json.dumps(cleanup_binding(args.namespace, args.deployment, args.jobs, rows,
                                         json.load(args.cleanup_request), args.cleanup_job, draft=args.draft)))
    else:
        print(json.dumps(inventory(args.namespace, args.deployment, args.jobs, rows)))
