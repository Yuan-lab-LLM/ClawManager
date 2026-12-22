#!/usr/bin/env python3
"""Render the registered trial resources and wire an observed application Deployment."""

import argparse
from datetime import datetime
import ipaddress
import json
from pathlib import Path, PurePosixPath
import re
import sys


TEMPLATE = Path(__file__).resolve().parents[1] / "deployments/k8s/system-backup-trial-prepare.yaml.template"
REVISION_ANNOTATION = "clawmanager.io/trial-environment-revision"
MATERIAL_ANNOTATION = "clawmanager.io/trial-material-namespace"
COMMAND = "/usr/local/bin/system-backup-trial-prepare"
APP_MATERIALS = "/var/run/clawmanager-trial"
IMPORTER_CONTAINER = "trial-artifact-import"
HERMES_SOURCE_CONTAINER = "trial-hermes-source"
HERMES_SOURCE_WORKSPACE = "trial-hermes-workspace"
HERMES_SOURCE_SOCKET_DIR = "/run/clawmanager-trial/hermes-source"
HERMES_TARGET_SOCKET_DIR = "/run/clawmanager-trial/hermes-target"
RUNTIME_WORKSPACE_TARGET_ROOT = "/run/clawmanager-trial/workspace"
TEAM_RUNTIME_LEASE = "clawmanager-controlplane-leader"
TEAM_SCHEDULER_LEASE = "clawmanager-runtime-scheduler"
SOURCE_WORKSPACE_SELECTION = "trial-app-workspace-selection"
TRIAL_ENV = "SYSTEM_BACKUP_TRIAL_"
PLACEHOLDER = re.compile(r"\$\{([A-Z][A-Z0-9_]*)\}")
WORKSPACE_BLOCK = re.compile(r"^ *# trial-workspace-begin\r?\n.*?^ *# trial-workspace-end\r?\n", re.MULTILINE | re.DOTALL)
LABEL = re.compile(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?")
IMAGE = re.compile(r"[a-z0-9][a-z0-9./:_-]{0,254}@sha256:[a-f0-9]{64}")
UUID = re.compile(r"[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}")
SHA256 = re.compile(r"[a-f0-9]{64}")
DATABASE = re.compile(r"[a-z][a-z0-9_]{0,63}")

PLACEMENT = {"cluster", "namespace", "image", "service_account", "artifact_claim", "key_secret"}
OPTIONAL_PLACEMENT = {"artifact_storage_class", "workspace_claim", "workspace_storage_class", "instance_storage_class"}
ACCOUNT_FIELDS = {
    "source": {"source_read_secret"},
    "target": {"restore_write_secret", "restore_read_secret"},
}
PREPARATION = {
    "revision", "job_name", "service_account", "profile_configmap", "database", "server_uuid",
    "account_host", "owner_dsn_secret", "ca_configmap", "run_as_user", "run_as_group", "volume_group",
}


def unique_object(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("duplicate JSON field")
    return result


def load_json(path):
    limit = 1 << 20
    if path == "-":
        raw = sys.stdin.buffer.read(limit + 1)
    else:
        with Path(path).open("rb") as stream:
            raw = stream.read(limit + 1)
    if len(raw) > limit:
        raise ValueError("registration input exceeds the size limit")
    try:
        return json.loads(raw.decode("utf-8-sig"), object_pairs_hook=unique_object)
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise ValueError("registration input must be UTF-8 JSON") from exc


def require_fields(obj, required, optional, label):
    if not isinstance(obj, dict) or not required <= obj.keys() or obj.keys() - required - optional:
        raise ValueError(f"missing or unexpected fields in {label}")


def matches(value, pattern):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def dns_name(value):
    return isinstance(value, str) and len(value) <= 253 and all(matches(part, LABEL) for part in value.split("."))


def mysql_host(value):
    if value in ("%", "localhost"):
        return True
    if not isinstance(value, str) or "%" in value:
        return False
    try:
        ipaddress.ip_address(value)
    except ValueError:
        return False
    return True


def output_secrets(placement, side):
    roles = ["source_read_secret"] if side == "source" else ["restore_write_secret", "restore_read_secret", "runtime_secret"]
    return [placement["key_secret"]] + [placement[role] for role in roles if role in placement]


def valid_workspace_root(value):
    return (isinstance(value, str) and 0 < len(value.encode("utf-8")) <= 240 and value != "home" and
            not any(ch in value for ch in "\\:\x00\r\n") and
            all(part and not part.startswith(".") for part in value.split("/")))


def valid_project_root(value):
    return (isinstance(value, str) and 0 < len(value.encode("utf-8")) <= 480 and value.startswith("/") and
            not value.startswith("//") and value != "/" and str(PurePosixPath(value)) == value and
            ".." not in PurePosixPath(value).parts and "\\" not in value and
            all(ord(character) >= 32 and ord(character) != 127 for character in value))


def pro_history_registration(source):
    for runtime, history in (("hermes", source.get("hermes_history")),
                             (source.get("native_history", {}).get("runtime"), source.get("native_history"))):
        if history is not None and "pro_source_claim" in history:
            return runtime, history
    return None, None


def validate(config):
    require_fields(config, {"migration_catalog_sha256", "target_isolation_confirmed", "source", "target"}, {"instance_contents"}, "registration")
    if not matches(config["migration_catalog_sha256"], SHA256) or config["target_isolation_confirmed"] is not True:
        raise ValueError("a pinned migration catalog and confirmed target isolation are required")
    for side, accounts in ACCOUNT_FIELDS.items():
        placement = config[side]
        required = PLACEMENT | accounts | {"prepare"}
        optional = OPTIONAL_PLACEMENT.copy()
        if side == "source":
            optional.update({"hermes_history", "native_history", "workspace_files", "team_backup", "team_backups", "lite_site_snapshot_uid",
                             "ai_gateway_backup", "skill_hub_backup", "resources_backup",
                             "openclaw_config_backup", "site_settings_backup"})
        if side == "target":
            required.add("instance_storage_class")
            optional.update({"runtime_secret", "runtime_activation", "team_redis_secret", "team_manager_service", "skill_hub_claim"})
        require_fields(placement, required, optional, side)
        if not matches(placement["namespace"], LABEL) or not matches(placement["image"], IMAGE):
            raise ValueError(f"invalid namespace or unpinned image in {side}")
        structured = {"namespace", "image", "prepare", "hermes_history", "native_history", "workspace_files",
                      "runtime_activation", "team_backup", "team_backups", "ai_gateway_backup", "skill_hub_backup", "resources_backup",
                      "openclaw_config_backup", "site_settings_backup", "lite_site_snapshot_uid"}
        if any(not dns_name(value) for key, value in placement.items() if key not in structured):
            raise ValueError(f"invalid resource name in {side}")
        if ("workspace_storage_class" in placement and "workspace_claim" not in placement) or placement.get("workspace_claim") == placement["artifact_claim"]:
            raise ValueError(f"invalid workspace and artifact claims in {side}")
        if "runtime_activation" in placement:
            activation = placement["runtime_activation"]
            require_fields(activation, {"deployment", "uid", "container"}, {"enable_runtime_pools"}, "target.runtime_activation")
            if (not dns_name(activation["deployment"]) or not matches(activation["container"], LABEL)
                    or not matches(activation["uid"], UUID) or not placement.get("runtime_secret")
                    or not isinstance(activation.get("enable_runtime_pools", False), bool)
                    or not placement.get("workspace_claim")):
                raise ValueError("runtime activation requires a registered target Deployment and workspace")
        if "hermes_history" in placement:
            hermes = placement["hermes_history"]
            require_fields(hermes, {"image", "script_configmap", "user_id", "instance_id", "run_as_user"},
                           {"pro_source_claim"}, "source.hermes_history")
            if (not placement.get("workspace_claim") or not matches(hermes["image"], IMAGE) or
                    not dns_name(hermes["script_configmap"]) or
                    any(type(hermes[key]) is not int or not 0 < hermes[key] < 2**31 for key in ("user_id", "instance_id", "run_as_user"))):
                raise ValueError("Hermes source requires a registered workspace snapshot, pinned image, and positive identities")
        if "native_history" in placement:
            native = placement["native_history"]
            require_fields(native, {"runtime", "image", "script_configmap", "user_id", "instance_id", "run_as_user",
                                    "source_project_root", "target_project_root"}, {"pro_source_claim"}, "source.native_history")
            if ("hermes_history" in placement or native["runtime"] not in ("opencode", "openclaw", "deepseek-harness") or
                    not placement.get("workspace_claim") or
                    not matches(native["image"], IMAGE) or not dns_name(native["script_configmap"]) or
                    not all(valid_project_root(native[key]) for key in ("source_project_root", "target_project_root")) or
                    any(type(native[key]) is not int or not 0 < native[key] < 2**31 for key in ("user_id", "instance_id", "run_as_user"))):
                raise ValueError("native history requires a registered instance, distinct workspace, pinned image and canonical project roots")
        if "workspace_files" in placement:
            workspace = placement["workspace_files"]
            require_fields(workspace, {"user_id", "instance_id", "runtime", "relative_root"}, set(), "source.workspace_files")
            if (not placement.get("workspace_claim") or not valid_workspace_root(workspace["relative_root"]) or
                    workspace["runtime"] not in ("hermes", "openclaw", "opencode", "deepseek-harness") or
                    any(type(workspace[key]) is not int or not 0 < workspace[key] < 2**31 for key in ("user_id", "instance_id"))):
                raise ValueError("workspace file selection requires a registered snapshot, instance and approved relative root")
        job = placement["prepare"]
        require_fields(job, PREPARATION, set(), f"{side}.prepare")
        if not matches(job["revision"], LABEL) or not matches(job["job_name"], LABEL):
            raise ValueError(f"invalid Job name or revision in {side}")
        if any(not dns_name(job[key]) for key in ("service_account", "profile_configmap", "owner_dsn_secret", "ca_configmap")):
            raise ValueError(f"invalid preparation resource name in {side}")
        if "hermes_history" in placement and placement["hermes_history"]["script_configmap"] in {job["profile_configmap"], job["ca_configmap"]}:
            raise ValueError("the Hermes collector script requires a dedicated ConfigMap")
        native = config["source"].get("native_history")
        if native and (native["script_configmap"] in {job["profile_configmap"], job["ca_configmap"]} or not placement.get("workspace_claim")):
            raise ValueError("native history requires a dedicated ConfigMap and workspace on both sides")
        if not matches(job["database"], DATABASE) or not matches(job["server_uuid"], UUID) or not mysql_host(job["account_host"]):
            raise ValueError(f"invalid MySQL identity in {side}")
        if any(type(job[key]) is not int or not 0 < job[key] < 2**31 for key in ("run_as_user", "run_as_group", "volume_group")):
            raise ValueError(f"invalid non-root IDs in {side}")
        outputs = output_secrets(placement, side)
        if job["service_account"] == placement["service_account"] or len(set(outputs)) != len(outputs) or job["owner_dsn_secret"] in outputs:
            raise ValueError(f"preparation and application identities or Secrets overlap in {side}")
    source, target = config["source"], config["target"]
    if not isinstance(source.get("ai_gateway_backup", False), bool):
        raise ValueError("source.ai_gateway_backup must be a boolean")
    if not isinstance(source.get("resources_backup", False), bool):
        raise ValueError("source.resources_backup must be a boolean")
    for extension, base in (("openclaw_config_backup", "skill_hub_backup"), ("site_settings_backup", "resources_backup")):
        enabled = source.get(extension, False)
        if not isinstance(enabled, bool) or (enabled and source.get(base) is not True):
            raise ValueError(f"source.{extension} requires source.{base}")
    skill_hub = source.get("skill_hub_backup", False)
    if not isinstance(skill_hub, bool) or skill_hub != ("skill_hub_claim" in target):
        raise ValueError("source.skill_hub_backup requires a dedicated target.skill_hub_claim")
    if skill_hub and target["skill_hub_claim"] in {target["artifact_claim"], target.get("workspace_claim")}:
        raise ValueError("target.skill_hub_claim overlaps the archive or workspace")
    validate_team_backup(config, source, target)
    if "lite_site_snapshot_uid" in source:
        if (not matches(source["lite_site_snapshot_uid"], UUID) or not source.get("workspace_claim") or
                not target.get("workspace_claim") or target.get("workspace_storage_class") != target["instance_storage_class"] or
                not target.get("runtime_activation") or
                "instance_contents" in config or
                source.keys() & {"hermes_history", "native_history", "workspace_files"} or
                any(team["snapshot_claim_uid"] != source["lite_site_snapshot_uid"] for team in registered_teams(source))):
            raise ValueError("Lite site backup requires a shared snapshot, isolated target workspace and runtime entry registration")
    runtime, pro = pro_history_registration(source)
    if pro:
        claim = pro["pro_source_claim"]
        scope = source.get("workspace_files")
        suffix = f'-user-{pro["user_id"]}'
        namespace_prefix = target["namespace"].removesuffix(suffix)
        name = "Hermes Pro" if runtime == "hermes" else "Native Pro"
        if (not dns_name(claim) or claim in {source["workspace_claim"], source["artifact_claim"]} or
                not target.get("workspace_claim") or target.get("workspace_storage_class") != target["instance_storage_class"] or
                not target["namespace"].endswith(suffix) or not namespace_prefix.startswith("cm-drill-") or
                not matches(namespace_prefix, LABEL) or "--" in namespace_prefix or
                pro["script_configmap"] in {target["prepare"]["profile_configmap"], target["prepare"]["ca_configmap"]} or
                (scope and (scope["runtime"] != runtime or scope["user_id"] != pro["user_id"] or
                            scope["instance_id"] != pro["instance_id"] or not scope["relative_root"].startswith("home/")))):
            raise ValueError(f"{name} requires an instance-bound source snapshot and dedicated compatible target claim")
        if runtime != "hermes" and any(pro[key] != "/config" and not pro[key].startswith("/config/")
                                       for key in ("source_project_root", "target_project_root")):
            raise ValueError("Native Pro project roots must be inside the instance volume mounted at /config")
    if not target["namespace"].startswith("cm-drill-") or not target["prepare"]["database"].startswith("cm_drill_trial_"):
        raise ValueError("the target namespace and database must be trial-isolated")
    if source["prepare"]["server_uuid"] == target["prepare"]["server_uuid"]:
        raise ValueError("the source and target MySQL UUIDs must differ")
    if source["cluster"] == target["cluster"] and source["namespace"] == target["namespace"]:
        raise ValueError("source and target namespaces must differ on the same cluster")
    if "instance_contents" in config:
        validate_instance_contents(config)
    if skill_hub and any(entry["target_workspace_claim"] == target["skill_hub_claim"] for entry in config.get("instance_contents", [])):
        raise ValueError("target.skill_hub_claim overlaps an instance workspace")


def registered_teams(source):
    if "team_backups" in source:
        return source["team_backups"]
    return [source["team_backup"]] if "team_backup" in source else []


def team_owner_namespace(team, target):
    return f'{target["namespace"]}-user-{team["user_id"]}'


def validate_team_backup(config, source, target):
    if "team_backups" in source:
        teams = source["team_backups"]
        if "team_backup" in source or not isinstance(teams, list) or not 1 <= len(teams) <= 1024:
            raise ValueError("register 1 to 1024 Teams using a single registration format")
    teams = registered_teams(source)
    if not teams:
        if {"team_redis_secret", "team_manager_service"} & target.keys():
            raise ValueError("Team target configuration requires a registered Team")
        return
    for team in teams:
        validate_team_registration(config, source, target, team)
    if len({team["team_id"] for team in teams}) != len(teams) or len({team["snapshot_claim_uid"] for team in teams}) != 1:
        raise ValueError("registered Teams must be distinct and use the same snapshot claim")


def validate_team_registration(config, source, target, team):
    require_fields(team, {"team_id", "user_id", "source_claim", "stop_operation_id", "snapshot_at", "snapshot_claim_uid"}, set(), "source Team")
    snapshot_at = team["snapshot_at"]
    if not isinstance(snapshot_at, str) or not re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)", snapshot_at):
        raise ValueError("Team snapshot time must be RFC3339")
    try:
        datetime.fromisoformat(snapshot_at.replace("Z", "+00:00"))
    except ValueError as exc:
        raise ValueError("invalid Team snapshot time") from exc
    if (any(type(team[key]) is not int or not 0 < team[key] < 2**31 for key in ("team_id", "user_id"))
            or not dns_name(team["source_claim"]) or not matches(team["stop_operation_id"], UUID) or not matches(team["snapshot_claim_uid"], UUID)
            or not source.get("workspace_claim") or source["workspace_claim"] == team["source_claim"]
            or not target.get("workspace_claim") or target.get("workspace_storage_class") != target["instance_storage_class"]
            or not target.get("team_redis_secret") or target["team_redis_secret"] in output_secrets(target, "target")
            or not matches(target.get("team_manager_service", "clawmanager-gateway"), LABEL)
            or not target.get("runtime_activation")
            or not matches(team_owner_namespace(team, target), LABEL)
            or "instance_contents" in config or {"hermes_history", "native_history", "workspace_files"} & source.keys()):
        raise ValueError("Team backup requires stopped Teams, separate snapshot, isolated workspace, Redis and runtime entry registration")


def instance_placement(config, entry):
    source = {**config["source"], "workspace_claim": entry["source_workspace_claim"]}
    source.update((key, value) for key, value in entry.items() if key in ("hermes_history", "native_history", "workspace_files"))
    target = {**config["target"], "workspace_claim": entry["target_workspace_claim"]}
    return {**{key: value for key, value in config.items() if key != "instance_contents"}, "source": source, "target": target}


def validate_instance_contents(config):
    entries = config["instance_contents"]
    source, target = config["source"], config["target"]
    history_fields = {"hermes_history", "native_history"}
    if (not isinstance(entries, list) or not 1 <= len(entries) <= 16 or
            source.keys() & (history_fields | {"workspace_files"}) or not target.get("workspace_claim")):
        raise ValueError("multiple instance contents require a shared target workspace and separate registrations")
    ids, source_claims, target_claims = set(), set(), set()
    for entry in entries:
        require_fields(entry, {"source_workspace_claim", "target_workspace_claim"}, history_fields | {"workspace_files"}, "instance contents")
        if len(entry.keys() & history_fields) != 1:
            raise ValueError("each registered instance needs one history adapter")
        placement = instance_placement(config, entry)
        validate(placement)
        history = entry.get("hermes_history") or entry["native_history"]
        runtime = history.get("runtime", "hermes")
        identity = history["instance_id"]
        scope = entry.get("workspace_files")
        if (identity in ids or entry["target_workspace_claim"] == target["artifact_claim"] or
                (scope is not None and (scope["runtime"] != runtime or scope["instance_id"] != identity or scope["user_id"] != history["user_id"]))):
            raise ValueError("duplicate or conflicting instance registration")
        ids.add(identity)
        dest = entry["target_workspace_claim"]
        if "pro_source_claim" in history:
            original = history["pro_source_claim"]
            if original in source_claims or dest in target_claims or dest == target["workspace_claim"]:
                raise ValueError("each Pro instance requires exclusive source and target claims")
            source_claims.add(original)
            target_claims.add(dest)
        elif dest != target["workspace_claim"]:
            raise ValueError("Lite instances must use the registered shared workspace")
    if source_claims.intersection(entry["source_workspace_claim"] for entry in entries):
        raise ValueError("a source snapshot cannot mount a registered live Pro claim")


def template_inputs(config, side):
    local, source, target = config[side], config["source"], config["target"]
    job = local["prepare"]
    claims = [local["artifact_claim"]]
    if "workspace_claim" in local:
        claims.append(local["workspace_claim"])
    claims.extend(entry[side + "_workspace_claim"] for entry in config.get("instance_contents", []))
    claims = list(dict.fromkeys(claims))
    return {
        "NAMESPACE": local["namespace"], "APP_IMAGE_DIGEST": local["image"],
        "APP_SERVICE_ACCOUNT": local["service_account"], "PREPARE_SERVICE_ACCOUNT": job["service_account"],
        "PREPARE_JOB_NAME": job["job_name"], "PROFILE_REVISION": job["revision"],
        "LOCAL_OUTPUT_SECRET_NAMES_JSON": json.dumps(output_secrets(local, side)),
        "LOCAL_PVC_NAMES_JSON": json.dumps(claims),
        "PREPARE_UID": str(job["run_as_user"]), "PREPARE_GID": str(job["run_as_group"]),
        "TRIAL_VOLUME_GID": str(job["volume_group"]), "MYSQL_DATABASE": job["database"],
        "MYSQL_ACCOUNT_HOST": job["account_host"], "MIGRATION_CATALOG_SHA256": config["migration_catalog_sha256"],
        "SOURCE_MYSQL_UUID": source["prepare"]["server_uuid"], "TARGET_MYSQL_UUID": target["prepare"]["server_uuid"],
        "TARGET_NAMESPACE": target["namespace"], "TARGET_INSTANCE_STORAGE_CLASS": target["instance_storage_class"],
        "TARGET_ISOLATION_CONFIRMED": "true", "ARCHIVE_WRITE_MOUNT_READ_ONLY": "false" if side == "source" else "true",
        "WORKSPACE_MOUNT_READ_ONLY": "true" if side == "source" else "false",
        "ENVIRONMENT_PROFILE_CONFIGMAP": job["profile_configmap"], "MYSQL_OWNER_DSN_SECRET": job["owner_dsn_secret"],
        "MYSQL_CA_CONFIGMAP": job["ca_configmap"], "ARTIFACT_PVC": local["artifact_claim"],
        "WORKSPACE_PVC": local.get("workspace_claim", ""),
    }


def render_template(template, values, workspace):
    if len(WORKSPACE_BLOCK.findall(template)) != 3:
        raise ValueError("unexpected workspace blocks in preparation template")
    if not workspace:
        template = WORKSPACE_BLOCK.sub("", template)
    names = set(PLACEHOLDER.findall(template))
    expected = values.keys() if workspace else values.keys() - {"WORKSPACE_MOUNT_READ_ONLY", "WORKSPACE_PVC"}
    if names != expected:
        raise ValueError("preparation template and renderer variables do not match")
    rendered = PLACEHOLDER.sub(lambda match: values[match[1]], template)
    if "${" in rendered:
        raise ValueError("unresolved preparation template placeholder")
    return rendered.rstrip() + "\n"


def resource(api_version, kind, namespace, name, **fields):
    return {"apiVersion": api_version, "kind": kind, "metadata": {"namespace": namespace, "name": name}, **fields}


def registration_manifests(config, side):
    source, target = config["source"], config["target"]
    values = template_inputs(config, side)
    rendered = render_template(TEMPLATE.read_text(encoding="utf-8"), values, "workspace_claim" in config[side])
    if side == "source" and source["cluster"] == target["cluster"]:
        api = "rbac.authorization.k8s.io/v1"
        name = source["prepare"]["job_name"] + "-target-key"
        role = resource(api, "Role", source["namespace"], name, rules=[{
            "apiGroups": [""], "resources": ["secrets"], "resourceNames": [source["key_secret"]], "verbs": ["get"],
        }])
        binding = resource(api, "RoleBinding", source["namespace"], name,
                           roleRef={"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name},
                           subjects=[{"kind": "ServiceAccount", "name": target["prepare"]["service_account"], "namespace": target["namespace"]}])
        rendered += "".join("---\n" + json.dumps(obj, indent=2) + "\n" for obj in (role, binding))
    if side == "target":
        api = "rbac.authorization.k8s.io/v1"
        name = target["prepare"]["job_name"] + "-inspect-runtime"
        rules = [{"apiGroups": ["apps"], "resources": ["deployments"], "verbs": ["get"],
                  "resourceNames": [f"{runtime}-runtime" for runtime in ("hermes", "openclaw", "opencode", "deepseek-harness")]}]
        claims = {entry["target_workspace_claim"] for entry in config.get("instance_contents", [])}
        if target.get("workspace_claim"):
            claims.add(target["workspace_claim"])
        if claims:
            rules.append({"apiGroups": [""], "resources": ["persistentvolumeclaims"],
                          "resourceNames": sorted(claims), "verbs": ["get"]})
        role = resource(api, "Role", target["namespace"], name, rules=rules)
        binding = resource(api, "RoleBinding", target["namespace"], name,
                           roleRef={"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name},
                           subjects=[{"kind": "ServiceAccount", "name": target["service_account"], "namespace": target["namespace"]}])
        rendered += "".join("---\n" + json.dumps(obj, indent=2) + "\n" for obj in (role, binding))
    if side == "target" and "runtime_activation" in target:
        api = "rbac.authorization.k8s.io/v1"
        name = target["prepare"]["job_name"] + "-activate-runtime"
        role = resource(api, "Role", target["namespace"], name, rules=[{
            "apiGroups": ["apps"], "resources": ["deployments"],
            "resourceNames": [target["runtime_activation"]["deployment"]], "verbs": ["get", "patch"],
        }])
        binding = resource(api, "RoleBinding", target["namespace"], name,
                           roleRef={"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name},
                           subjects=[{"kind": "ServiceAccount", "name": target["service_account"], "namespace": target["namespace"]}])
        rendered += "".join("---\n" + json.dumps(obj, indent=2) + "\n" for obj in (role, binding))
    teams = registered_teams(source)
    if side == "target" and teams:
        api = "rbac.authorization.k8s.io/v1"
        buses_by_namespace = {}
        for team in teams:
            ns = team_owner_namespace(team, target)
            buses_by_namespace.setdefault(ns, []).append(f'clawreef-team-{team["team_id"]}-bus')
        name = "trial-restore-team-bus"
        for ns, buses in buses_by_namespace.items():
            role = resource(api, "Role", ns, name, rules=[{
                "apiGroups": [""], "resources": ["secrets"], "resourceNames": buses, "verbs": ["get", "update"],
            }])
            binding = resource(api, "RoleBinding", ns, name,
                               roleRef={"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name},
                               subjects=[{"kind": "ServiceAccount", "name": target["service_account"], "namespace": target["namespace"]}])
            rendered += "".join("---\n" + json.dumps(obj, indent=2) + "\n" for obj in (role, binding))
        ns = target["namespace"]
        name = "trial-team-runtime-leader"
        lease_names = [TEAM_RUNTIME_LEASE, TEAM_SCHEDULER_LEASE]
        leases = [resource("coordination.k8s.io/v1", "Lease", ns, lease) for lease in lease_names]
        role = resource(api, "Role", ns, name, rules=[{
            "apiGroups": ["coordination.k8s.io"], "resources": ["leases"],
            "resourceNames": lease_names, "verbs": ["get", "update"],
        }, {
            "apiGroups": [""], "resources": ["endpoints"],
            "resourceNames": [target.get("team_manager_service", "clawmanager-gateway")], "verbs": ["get"],
        }])
        binding = resource(api, "RoleBinding", ns, name,
                           roleRef={"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name},
                           subjects=[{"kind": "ServiceAccount", "name": target["service_account"], "namespace": ns}])
        rendered += "".join("---\n" + json.dumps(obj, indent=2) + "\n" for obj in (*leases, role, binding))
    if side == "source" and (teams or "lite_site_snapshot_uid" in source):
        api = "rbac.authorization.k8s.io/v1"
        ns = source["namespace"]
        name = "trial-inspect-team-snapshot"
        role = resource(api, "Role", ns, name, rules=[{
            "apiGroups": [""], "resources": ["persistentvolumeclaims"], "resourceNames": [source["workspace_claim"]], "verbs": ["get"],
        }])
        binding = resource(api, "RoleBinding", ns, name,
                           roleRef={"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name},
                           subjects=[{"kind": "ServiceAccount", "name": source["service_account"], "namespace": ns}])
        rendered += "".join("---\n" + json.dumps(obj, indent=2) + "\n" for obj in (role, binding))
    return rendered


def placeholders(config, side):
    local = config[side]
    items = []
    for name in output_secrets(local, side):
        secret = resource("v1", "Secret", local["namespace"], name, type="Opaque")
        secret["metadata"]["annotations"] = {MATERIAL_ANNOTATION: local["namespace"]}
        items.append(secret)
    if side == "target":
        for team in registered_teams(config["source"]):
            team_id = str(team["team_id"])
            ns = team_owner_namespace(team, local)
            secret = resource("v1", "Secret", ns, f"clawreef-team-{team_id}-bus", type="Opaque")
            secret["metadata"]["annotations"] = {MATERIAL_ANNOTATION: local["namespace"]}
            secret["metadata"]["labels"] = {"app": "clawreef", "managed-by": "clawreef", "team-id": team_id}
            items.append(secret)
    return {"apiVersion": "v1", "kind": "List", "items": items}


def bind_profile(config, side, observed):
    local = config[side]
    job = local["prepare"]
    values = template_inputs(config, side)
    try:
        metadata = observed["metadata"]
        pod = observed["spec"]["template"]["spec"]
        container, = pod["containers"]
        security = pod["securityContext"]
        worker_security = container["securityContext"]
        env = {item["name"]: item.get("value") for item in container["env"]}
        volumes = {item["name"]: item for item in pod["volumes"]}
        mounts = {item["mountPath"]: (item["name"], item.get("readOnly", False)) for item in container["volumeMounts"]}
        uid = metadata["uid"]
        env_variables = {
            "PREPARE_DATABASE": "MYSQL_DATABASE", "PREPARE_ACCOUNT_HOST": "MYSQL_ACCOUNT_HOST",
            "PREPARE_MIGRATION_CATALOG_SHA256": "MIGRATION_CATALOG_SHA256", "SOURCE_UUID": "SOURCE_MYSQL_UUID",
            "RESTORE_UUID": "TARGET_MYSQL_UUID", "RESTORE_NAMESPACE": "TARGET_NAMESPACE",
            "RESTORE_STORAGE_CLASS": "TARGET_INSTANCE_STORAGE_CLASS", "RESTORE_ISOLATED": "TARGET_ISOLATION_CONFIRMED",
        }
        expected_env = {"SYSTEM_BACKUP_TRIAL_" + name: values[key] for name, key in env_variables.items()}
        expected_env.update({
            "SYSTEM_BACKUP_TRIAL_ENVIRONMENT_PROFILE_FILE": "/trial/profile/environment.json",
            "SYSTEM_BACKUP_TRIAL_PREPARE_OWNER_DSN_FILE": "/trial/owner/dsn",
            "SYSTEM_BACKUP_TRIAL_READ_DIR": "/trial/archive-read",
            "SYSTEM_BACKUP_TRIAL_WRITE_DIR": "/trial/archive-write",
            "SSL_CERT_FILE": "/trial/ca/ca-bundle.crt",
        })
        expected_mounts = {
            "/trial/profile": ("profile", True), "/trial/owner": ("owner", True), "/trial/ca": ("database-ca", True),
            "/trial/archive-read": ("archive", True), "/trial/archive-write": ("archive", side == "target"),
        }
        if "workspace_claim" in local:
            expected_env["SYSTEM_BACKUP_TRIAL_PREPARE_WORKSPACE_DIR"] = "/trial/workspace"
            expected_mounts["/trial/workspace"] = ("workspace", side == "source")
            if volumes["workspace"]["persistentVolumeClaim"]["claimName"] != local["workspace_claim"]:
                raise ValueError("unregistered workspace claim")
        if (observed["apiVersion"] != "batch/v1" or observed["kind"] != "Job" or metadata["name"] != job["job_name"]
                or metadata["namespace"] != local["namespace"] or metadata["annotations"][REVISION_ANNOTATION] != job["revision"]
                or not matches(uid, UUID) or metadata.get("deletionTimestamp")):
            raise ValueError("unregistered Job identity")
        if (pod["serviceAccountName"] != job["service_account"] or pod.get("initContainers")
                or security.get("runAsNonRoot") is not True or security.get("runAsUser") != job["run_as_user"]
                or security.get("runAsGroup") != job["run_as_group"] or security.get("fsGroup") != job["volume_group"]
                or worker_security.get("allowPrivilegeEscalation") is not False or worker_security.get("readOnlyRootFilesystem") is not True
                or container["image"] != local["image"] or container["command"] != [COMMAND] or container.get("args")
                or env != expected_env or len(env) != len(container["env"])):
            raise ValueError("unregistered Job execution")
        if (set(volumes) != {name for name, _ in expected_mounts.values()} or len(volumes) != len(pod["volumes"])
                or mounts != expected_mounts or len(mounts) != len(container["volumeMounts"])
                or any(item.get("subPath") or item.get("subPathExpr") for item in container["volumeMounts"])
                or volumes["profile"]["configMap"]["name"] != job["profile_configmap"]
                or volumes["owner"]["secret"]["secretName"] != job["owner_dsn_secret"]
                or volumes["owner"]["secret"]["defaultMode"] != 0o440
                or volumes["database-ca"]["configMap"]["name"] != job["ca_configmap"]
                or volumes["archive"]["persistentVolumeClaim"]["claimName"] != local["artifact_claim"]):
            raise ValueError("unregistered Job mounts")
    except (AttributeError, KeyError, TypeError, ValueError) as exc:
        raise ValueError("observed Job does not match the registered preparation") from exc
    result = {"revision": job["revision"], "side": side, "prepare_job": {"name": job["job_name"], "uid": uid}}
    for endpoint in ("source", "target"):
        result[endpoint] = {key: value for key, value in config[endpoint].items() if key != "prepare"}
    if "instance_contents" in config:
        result["instance_contents"] = config["instance_contents"]
    return resource("v1", "ConfigMap", local["namespace"], job["profile_configmap"], data={"environment.json": json.dumps(result, indent=2) + "\n"})


def history_workspace_home(runtime, history):
    return f'{runtime}/user-{history["user_id"]}/instance-{history["instance_id"]}/home'


def target_workspace_root(source):
    real_path_runtimes = ("openclaw", "deepseek-harness")
    if (pro_history_registration(source)[1] is not None or
            source.get("native_history", {}).get("runtime") in real_path_runtimes or
            source.get("workspace_files", {}).get("runtime") in real_path_runtimes):
        # OpenClaw checks real directory ancestors, and DeepSeek keys sessions by real project paths.
        return RUNTIME_WORKSPACE_TARGET_ROOT
    return APP_MATERIALS + "/workspace"


def app_materials(config, side, source_workspace=None, artifact_import=False, target_pro_home=None):
    local = config[side]
    preparation = local["prepare"]
    volumes, mounts = [], []

    def attach(name, location, volume, read_only=True):
        volumes.append({"name": name, **volume})
        mounts.append({"name": name, "mountPath": APP_MATERIALS + "/" + location, **({"readOnly": True} if read_only else {})})

    def config_map(name, location, config_name, key):
        attach(name, location, {"configMap": {
            "name": config_name, "defaultMode": 0o644, "items": [{"key": key, "path": key}],
        }})
        return APP_MATERIALS + "/" + location + "/" + key

    def secret(name, location, secret_name, key):
        # Empty placeholders let the application start and activate the Job.
        # Whole directory mounts receive subsequent kubelet Secret updates.
        attach(name, location, {"secret": {
            "secretName": secret_name, "optional": True, "defaultMode": 0o440, "items": [{"key": key, "path": key}],
        }})
        return APP_MATERIALS + "/" + location + "/" + key

    profile = config_map("trial-app-profile", "profile", preparation["profile_configmap"], "environment.json")
    ca = config_map("trial-app-ca", "ca", preparation["ca_configmap"], "ca-bundle.crt")
    key = secret("trial-app-key", "key", local["key_secret"], "key")
    claim = {"claimName": local["artifact_claim"]}
    if side == "target" and not artifact_import:
        claim["readOnly"] = True
    archive_volume = "trial-import-write" if artifact_import else "trial-app-archive"
    attach(archive_volume, "archive-read", {"persistentVolumeClaim": claim})

    settings = {
        "ENVIRONMENT_PROFILE_FILE": profile, "KEY_FILE": key, "READ_DIR": APP_MATERIALS + "/archive-read",
        "SOURCE_DSN_FILE": "", "SOURCE_UUID": "", "WRITE_DIR": "",
        "RESTORE_DSN_FILE": "", "RESTORE_READ_DSN_FILE": "", "RESTORE_UUID": "",
        "RESTORE_ISOLATED": "", "RESTORE_NAMESPACE": "", "RESTORE_STORAGE_CLASS": "",
        "RUNTIME_BACKUP_ID": "", "RUNTIME_DSN_FILE": "", "PREPARE_OWNER_DSN_FILE": "",
    }
    if side == "source":
        mounts.append({"name": "trial-app-archive", "mountPath": APP_MATERIALS + "/archive-write"})
        settings.update(
            SOURCE_UUID=preparation["server_uuid"], WRITE_DIR=APP_MATERIALS + "/archive-write",
            SOURCE_DSN_FILE=secret("trial-app-source-reader", "source-reader", local["source_read_secret"], "dsn"),
        )
        if "workspace_files" in local:
            scope = local["workspace_files"]
            relative = scope["relative_root"]
            if pro_history_registration(local)[1] is not None:
                subpath = relative.removeprefix("home/")
            else:
                subpath = f'{scope["runtime"]}/user-{scope["user_id"]}/instance-{scope["instance_id"]}/{relative}'
            workspace = source_workspace or SOURCE_WORKSPACE_SELECTION
            if source_workspace is None:
                volumes.append({"name": workspace, "persistentVolumeClaim": {
                    "claimName": local["workspace_claim"], "readOnly": True,
                }})
            mounts.append({
                "name": workspace, "mountPath": APP_MATERIALS + "/workspace-selection", "readOnly": True,
                "subPath": subpath,
            })
            settings["WORKSPACE_FILES_SELECTION_ROOT"] = APP_MATERIALS + "/workspace-selection"
        if "lite_site_snapshot_uid" in local:
            attach("trial-lite-source", "lite-source", {"persistentVolumeClaim": {
                "claimName": local["workspace_claim"], "readOnly": True,
            }})
            settings["LITE_SITE_SOURCE_ROOT"] = APP_MATERIALS + "/lite-source"
        teams = registered_teams(local)
        if teams:
            volumes.append({"name": "trial-team-source", "persistentVolumeClaim": {
                "claimName": local["workspace_claim"], "readOnly": True,
            }})
            root = APP_MATERIALS + "/team-source"
            settings["TEAM_WORKSPACE_SOURCE_ROOT"] = root
            for team in teams:
                mount_path = f'{root}/{team["team_id"]}' if "team_backups" in local else root
                mounts.append({"name": "trial-team-source", "mountPath": mount_path,
                               "subPath": f'teams/user-{team["user_id"]}/team-{team["team_id"]}-shared', "readOnly": True})
    else:
        settings.update(
            RESTORE_UUID=preparation["server_uuid"], RESTORE_ISOLATED="true",
            RESTORE_NAMESPACE=local["namespace"], RESTORE_STORAGE_CLASS=local["instance_storage_class"],
            RESTORE_DSN_FILE=secret("trial-app-writer", "writer", local["restore_write_secret"], "dsn"),
            RESTORE_READ_DSN_FILE=secret("trial-app-reader", "reader", local["restore_read_secret"], "dsn"),
        )
        if "workspace_claim" in local:
            attach("trial-app-workspace", "workspace", {
                "persistentVolumeClaim": {"claimName": local["workspace_claim"]},
            }, read_only=False)
            full_workspace = config.get("instance_contents") or registered_teams(config["source"]) or "lite_site_snapshot_uid" in config["source"]
            workspace_root = RUNTIME_WORKSPACE_TARGET_ROOT if full_workspace else target_workspace_root(config["source"])
            mounts[-1]["mountPath"] = workspace_root + "/" + target_pro_home if target_pro_home else workspace_root
            settings["WORKSPACE_FILES_TARGET_ROOT"] = workspace_root
        if "team_redis_secret" in local:
            settings["TEAM_REDIS_URL_FILE"] = secret("trial-team-redis", "team-redis", local["team_redis_secret"], "url")
        if "skill_hub_claim" in local:
            settings["SKILL_HUB_ROOT"] = APP_MATERIALS + "/skill-hub"
            attach("trial-skill-hub", "skill-hub", {
                "persistentVolumeClaim": {"claimName": local["skill_hub_claim"]},
            }, read_only=False)
    env = [{"name": TRIAL_ENV + name, "value": value} for name, value in settings.items()]
    env.append({"name": "SSL_CERT_FILE", "value": ca})
    if side == "target" and registered_teams(config["source"]):
        env.append({"name": "CLAWMANAGER_LEADER_LEASE_NAME", "value": TEAM_RUNTIME_LEASE})
    return volumes, mounts, env


def patch_list(patch, parent, field, path, entries, key):
    observed = parent.get(field, [])
    if not isinstance(observed, list):
        raise ValueError(f"invalid observed Deployment {field}")
    additions = []
    for entry in entries:
        candidates = [item for item in observed if item.get(key) == entry[key]]
        if not candidates:
            additions.append(entry)
        elif candidates != [entry] and not (
            field == "env" and entry.get("value") == "" and candidates == [{"name": entry["name"]}]
        ):
            # The Kubernetes API omits the value field for explicitly empty environment values.
            raise ValueError(f"conflicting Deployment {field} entry {entry[key]}")
    if field not in parent and additions:
        patch.append({"op": "add", "path": path, "value": additions})
    else:
        patch.extend({"op": "add", "path": path + "/-", "value": item} for item in additions)


def artifact_import_materials(local):
    preparation = local["prepare"]
    socket_dir = APP_MATERIALS + "/import-socket"
    socket = socket_dir + "/delivery.sock"
    write_dir = APP_MATERIALS + "/import-write"
    volumes = [
        {"name": "trial-import-socket", "emptyDir": {}},
        {"name": "trial-import-no-token", "emptyDir": {}},
    ]
    socket_mount = {"name": "trial-import-socket", "mountPath": socket_dir}
    settings = {
        "ENVIRONMENT_PROFILE_FILE": APP_MATERIALS + "/profile/environment.json",
        "RESTORE_NAMESPACE": local["namespace"],
        "RESTORE_STORAGE_CLASS": local["instance_storage_class"],
        "IMPORT_SOCKET": socket,
        "IMPORT_WRITE_DIR": write_dir,
    }
    importer = {
        "name": IMPORTER_CONTAINER, "image": local["image"], "imagePullPolicy": "IfNotPresent",
        "command": ["/usr/local/bin/system-backup-trial-import"],
        "terminationMessagePath": "/dev/termination-log", "terminationMessagePolicy": "File", "resources": {},
        "securityContext": {
            "runAsNonRoot": True, "runAsUser": preparation["run_as_user"],
            "runAsGroup": preparation["volume_group"], "allowPrivilegeEscalation": False,
            "readOnlyRootFilesystem": True, "capabilities": {"drop": ["ALL"]},
            "seccompProfile": {"type": "RuntimeDefault"},
        },
        "volumeMounts": [
            socket_mount,
            {"name": "trial-app-profile", "mountPath": APP_MATERIALS + "/profile", "readOnly": True},
            {"name": "trial-import-write", "mountPath": write_dir},
            {"name": "trial-import-no-token", "mountPath": "/var/run/secrets/kubernetes.io/serviceaccount", "readOnly": True},
        ],
        "env": [{"name": TRIAL_ENV + name, "value": value} for name, value in settings.items()],
    }
    return volumes, {**socket_mount, "readOnly": True}, {"name": TRIAL_ENV + "IMPORT_SOCKET", "value": socket}, importer


def hermes_source_script(local):
    return hermes_history_script(local, local.get("hermes_history"))


def hermes_history_script(local, hermes):
    if hermes is None:
        raise ValueError("Hermes source is not registered")
    script = Path(__file__).with_name("system-backup-trial-hermes-history.py").read_text(encoding="utf-8")
    return resource("v1", "ConfigMap", local["namespace"], hermes["script_configmap"],
                    immutable=True, data={"history.py": script})


def hermes_history_materials(local, hermes, workspace, socket_dir, *, source):
    root = "/workspaces" if source else RUNTIME_WORKSPACE_TARGET_ROOT
    scratch = "/trial-snapshot"
    pro = "pro_source_claim" in hermes
    command = ["/opt/hermes-agent/.venv/bin/python", "-B", "/trial-script/history.py"]
    environment = [{"name": "PYTHONPATH", "value": "/opt/hermes-agent"}]
    if pro:
        command = ["/bin/sh", "-ec", """
if [ -x /usr/local/lib/hermes-agent/venv/bin/python ]; then
    export PYTHONPATH=/usr/local/lib/hermes-agent
    exec /usr/local/lib/hermes-agent/venv/bin/python -B /trial-script/history.py "$@"
fi
export PYTHONPATH=/opt/hermes-agent
exec /opt/hermes-agent/.venv/bin/python -B /trial-script/history.py "$@"
""".strip(), "trial-hermes-history"]
        environment = []
    socket_mount = {"name": "trial-hermes-socket", "mountPath": socket_dir}
    address = socket_mount["mountPath"] + "/history.sock"
    volumes = [
        {"name": "trial-hermes-socket", "emptyDir": {}},
        {"name": "trial-hermes-no-token", "emptyDir": {}},
        {"name": "trial-hermes-script", "configMap": {"name": hermes["script_configmap"], "defaultMode": 0o444,
                                                      "items": [{"key": "history.py", "path": "history.py"}]}},
    ]
    workspace_path = root + "/" + history_workspace_home("hermes", hermes) if pro else root
    container = {
        "name": HERMES_SOURCE_CONTAINER if source else "trial-hermes-target",
        "image": hermes["image"], "imagePullPolicy": "IfNotPresent",
        "command": command,
        "args": ["serve-source" if source else "serve", "--workspace-root", root, "--socket", address],
        **({"env": environment} if environment else {}),
        "terminationMessagePath": "/dev/termination-log", "terminationMessagePolicy": "File", "resources": {},
        "securityContext": {
            "runAsNonRoot": True, "runAsUser": hermes["run_as_user"], "runAsGroup": local["prepare"]["volume_group"],
            "allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
            "capabilities": {"drop": ["ALL"]}, "seccompProfile": {"type": "RuntimeDefault"},
        },
        "volumeMounts": [socket_mount,
            {"name": workspace, "mountPath": workspace_path, **({"readOnly": True} if source else {})},
            {"name": "trial-hermes-script", "mountPath": "/trial-script", "readOnly": True},
            {"name": "trial-hermes-no-token", "mountPath": "/var/run/secrets/kubernetes.io/serviceaccount", "readOnly": True},
        ],
    }
    if source:
        volumes.insert(1, {"name": "trial-hermes-scratch", "emptyDir": {"sizeLimit": "1100Mi"}})
        volumes.append({"name": workspace, "persistentVolumeClaim": {"claimName": local["workspace_claim"], "readOnly": True}})
        container["args"].extend(["--snapshot-dir", scratch, "--user-id", str(hermes["user_id"]),
                                  "--instance-id", str(hermes["instance_id"])])
        container["volumeMounts"].insert(1, {"name": "trial-hermes-scratch", "mountPath": scratch})
        extras = {"HERMES_HISTORY_SOURCE_SOCKET": address, "HERMES_HISTORY_SOURCE_ROOT": root,
                  "HERMES_HISTORY_SOURCE_USER_ID": str(hermes["user_id"]), "HERMES_HISTORY_SOURCE_INSTANCE_ID": str(hermes["instance_id"])}
    else:
        extras = {"HERMES_HISTORY_SOCKET": address, "HERMES_HISTORY_TARGET_ROOT": root}
    return volumes, {**socket_mount, "readOnly": True}, [{"name": TRIAL_ENV + key, "value": value} for key, value in extras.items()], container


def native_history_script(config, side):
    native = config["source"].get("native_history")
    if native is None:
        raise ValueError("native history is not registered")
    directory = Path(__file__).parent
    files = {"system_backup_trial_opencode_store.py": "system_backup_trial_opencode_store.py"}
    worker = {"openclaw": "openclaw", "deepseek-harness": "deepseek"}.get(native["runtime"])
    if worker:
        javascript = f"system-backup-trial-{worker}-history.mjs"
        files.update({"history.py": f"system-backup-trial-{worker}-sidecar.py",
                      javascript: javascript,
                      "system-backup-trial-opencode-history.py": "system-backup-trial-opencode-history.py"})
    else:
        files["history.py"] = "system-backup-trial-opencode-history.py"
    return resource("v1", "ConfigMap", config[side]["namespace"], native["script_configmap"], immutable=True,
                    data={key: (directory / file).read_text(encoding="utf-8") for key, file in files.items()})


def native_history_materials(config, side, workspace):
    native, local = config["source"]["native_history"], config[side]
    runtime = native["runtime"]
    prefix = "trial-" + runtime
    source = side == "source"
    pro = "pro_source_claim" in native
    root = "/workspaces" if source else target_workspace_root(config["source"])
    project = native[side + "_project_root"]
    scratch = "/trial-snapshot"
    socket_dir = "/run/clawmanager-trial/" + runtime
    socket_mount = {"name": prefix + "-socket", "mountPath": socket_dir}
    address = socket_dir + "/history.sock"
    home = history_workspace_home(runtime, native)
    volumes = [
        {"name": prefix + "-socket", "emptyDir": {}},
        {"name": prefix + "-scratch", "emptyDir": {"sizeLimit": "2200Mi"}},
        {"name": prefix + "-no-token", "emptyDir": {}},
        {"name": prefix + "-script", "configMap": {"name": native["script_configmap"], "defaultMode": 0o444}},
    ]
    if source:
        volumes.append({"name": workspace, "persistentVolumeClaim": {"claimName": local["workspace_claim"], "readOnly": True}})
    identity = ["--user-id", str(native["user_id"]), "--instance-id", str(native["instance_id"])]
    placement = ["--socket", address, "--storage-root", root, "--scratch-root", scratch]
    if runtime in ("openclaw", "deepseek-harness"):
        args = [side, *identity, *placement, "--source-project", native["source_project_root"],
                "--target-project", native["target_project_root"]]
        if runtime == "openclaw":
            args.extend(["--cli", "/usr/local/lib/node_modules/openclaw/openclaw.mjs"])
        else:
            args.extend(["--package-file", "/usr/local/lib/node_modules/@deepseek-ai/dsh/package.json"])
    else:
        args = ["--workspace-root", project, *identity, "serve-workspace-" + side, *placement,
                "--binary", "/usr/local/bin/opencode"]
    container = {
        "name": prefix + "-history", "image": native["image"], "imagePullPolicy": "IfNotPresent",
        "command": ["python3", "-B", "/trial-script/history.py"],
        "args": args,
        "terminationMessagePath": "/dev/termination-log", "terminationMessagePolicy": "File", "resources": {},
        "securityContext": {
            "runAsNonRoot": True, "runAsUser": native["run_as_user"], "runAsGroup": local["prepare"]["volume_group"],
            "allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
            "capabilities": {"drop": ["ALL"]}, "seccompProfile": {"type": "RuntimeDefault"},
        },
        "volumeMounts": [socket_mount,
            {"name": prefix + "-scratch", "mountPath": scratch},
            {"name": workspace, "mountPath": root + "/" + home, **({} if pro else {"subPath": home}),
             **({"readOnly": True} if source else {})},
            {"name": prefix + "-script", "mountPath": "/trial-script", "readOnly": True},
            {"name": prefix + "-no-token", "mountPath": "/var/run/secrets/kubernetes.io/serviceaccount", "readOnly": True},
        ],
    }
    extras = ({"NATIVE_HISTORY_SOURCE_SOCKET": address, "NATIVE_HISTORY_SOURCE_ROOT": project,
               "NATIVE_HISTORY_SOURCE_USER_ID": str(native["user_id"]), "NATIVE_HISTORY_SOURCE_INSTANCE_ID": str(native["instance_id"])}
              if source else {"NATIVE_HISTORY_TARGET_SOCKET": address, "NATIVE_HISTORY_TARGET_ROOT": root})
    return volumes, {**socket_mount, "readOnly": True}, [{"name": TRIAL_ENV + key, "value": value} for key, value in extras.items()], container


def instance_content_materials(config, side, pod, application, base_mounts):
    local = config[side]
    if (pod.get("securityContext", {}).get("fsGroup") != local["prepare"]["volume_group"] or
            any(pod.get(flag) for flag in ("hostPID", "hostNetwork", "shareProcessNamespace"))):
        raise ValueError("instance contents require the registered Pod volume group and private adapters")
    volumes, mounts, env, workers = [], [], [], []
    restricted_claims = set()
    source_volumes = {}
    source = side == "source"
    for entry in config["instance_contents"]:
        singular = instance_placement(config, entry)
        historical = entry.get("hermes_history") or entry["native_history"]
        runtime = historical.get("runtime", "hermes")
        home = history_workspace_home(runtime, historical)
        is_pro = "pro_source_claim" in historical
        prefix = f'content-{historical["instance_id"]}-'
        local_claim = singular[side]["workspace_claim"]
        if source or is_pro:
            restricted_claims.add(local_claim)
        volume = "source-workspace" if source else "target-workspace" if is_pro else "trial-app-workspace"
        if runtime == "hermes":
            children, socket, variables, worker = hermes_history_materials(
                singular[side], historical, volume, HERMES_SOURCE_SOCKET_DIR if source else HERMES_TARGET_SOCKET_DIR,
                source=source)
            if not is_pro:
                mount = next(item for item in worker["volumeMounts"] if item["name"] == volume)
                mount["mountPath"] += "/" + home
                mount["subPath"] = home
        else:
            children, socket, variables, worker = native_history_materials(singular, side, volume)
            if not source and target_workspace_root(singular["source"]) != RUNTIME_WORKSPACE_TARGET_ROOT:
                old_root = target_workspace_root(singular["source"])
                worker["args"] = [RUNTIME_WORKSPACE_TARGET_ROOT if arg == old_root else arg for arg in worker["args"]]
                mount = next(item for item in worker["volumeMounts"] if item["name"] == volume)
                mount["mountPath"] = RUNTIME_WORKSPACE_TARGET_ROOT + "/" + home
                next(var for var in variables if var["name"].endswith("_TARGET_ROOT"))["value"] = RUNTIME_WORKSPACE_TARGET_ROOT
        names = {item["name"]: prefix + item["name"] for item in children}
        if source:
            if local_claim in source_volumes:
                children = [item for item in children if item["name"] != volume]
                names[volume] = source_volumes[local_claim]
            else:
                source_volumes[local_claim] = names[volume]
        if not source and is_pro:
            names[volume] = prefix + volume
            children.append({"name": volume, "persistentVolumeClaim": {"claimName": local_claim}})
            mounts.append({"name": names[volume], "mountPath": RUNTIME_WORKSPACE_TARGET_ROOT + "/" + home})
        for volume_spec in children:
            volume_spec["name"] = names[volume_spec["name"]]
        volumes.extend(children)
        for volume_mount in worker["volumeMounts"]:
            volume_mount["name"] = names.get(volume_mount["name"], volume_mount["name"])
        worker["name"] = prefix + "history"
        workers.append(worker)
        app_socket = "/run/clawmanager-trial/c-" + str(historical["instance_id"])
        mounts.append({**socket, "name": names[socket["name"]], "mountPath": app_socket})
        for var in variables:
            if var["name"].endswith("_SOCKET"):
                var["value"] = app_socket + "/history.sock"
        if source and entry.get("workspace_files") is not None:
            relative = entry["workspace_files"]["relative_root"]
            path = APP_MATERIALS + "/" + prefix + "files"
            subpath = relative.removeprefix("home/") if is_pro else home.removesuffix("/home") + "/" + relative
            mounts.append({"name": names[volume], "mountPath": path, "subPath": subpath, "readOnly": True})
            variables.append({"name": TRIAL_ENV + "WORKSPACE_FILES_SELECTION_ROOT", "value": path})
        if not source:
            variables.append({"name": TRIAL_ENV + "WORKSPACE_FILES_TARGET_ROOT", "value": RUNTIME_WORKSPACE_TARGET_ROOT})
        for var in variables:
            key = var["name"].removeprefix(TRIAL_ENV)
            env.append({**var, "name": TRIAL_ENV + f'CONTENT_{historical["instance_id"]}_' + key})
    declared = {item["name"]: item for item in volumes}
    restricted = set(declared)
    for item in pod.get("volumes", []):
        if (item.get("persistentVolumeClaim", {}).get("claimName") in restricted_claims and
                declared.get(item["name"]) != item):
            raise ValueError("observed Deployment exposes a registered instance workspace under an unexpected volume")
    for container in pod.get("containers", []) + pod.get("initContainers", []):
        if container in workers and container in pod["containers"]:
            continue
        if any(mount["name"] in restricted and not (container is application and mount in mounts + base_mounts)
               for mount in container.get("volumeMounts", [])) or any(
                device["name"] in restricted for device in container.get("volumeDevices", [])):
            raise ValueError("observed Deployment exposes a private instance adapter or workspace mount")
    return volumes, mounts, env, workers


def instance_content_scripts(config, side):
    objects = {}
    for entry in config.get("instance_contents", []):
        placement = instance_placement(config, entry)
        value = hermes_history_script(placement[side], entry["hermes_history"]) if "hermes_history" in entry else native_history_script(placement, side)
        name = value["metadata"]["name"]
        if name in objects and objects[name] != value:
            raise ValueError("instance adapters cannot share a ConfigMap name with different scripts")
        objects[name] = value
    return {"apiVersion": "v1", "kind": "List", "items": list(objects.values())}


def replace_legacy_target_archive(patch, pod, app, template, selected, claim):
    # Older targets declared a second, read-only volume for the same claim.
    legacy = {"name": "trial-app-archive", "persistentVolumeClaim": {"claimName": claim, "readOnly": True}}
    archive_mount = {"name": legacy["name"], "mountPath": APP_MATERIALS + "/archive-read", "readOnly": True}
    volumes = pod["volumes"].copy()
    mounts = app.get("volumeMounts", []).copy()
    volume_matches = [(i, v) for i, v in enumerate(volumes) if v["name"] == legacy["name"]]
    mount_matches = [(i, m) for i, m in enumerate(mounts) if m["name"] == legacy["name"]]
    if (len(volume_matches) != 1 or volume_matches[0][1] != legacy
            or len(mount_matches) != 1 or mount_matches[0][1] != archive_mount):
        raise ValueError("observed target Deployment has a conflicting legacy archive layout")
    volume_index = volume_matches[0][0]
    mount_index = mount_matches[0][0]
    volumes.pop(volume_index)
    mounts[mount_index] = {**archive_mount, "name": "trial-import-write"}
    patch.extend([
        {"op": "remove", "path": f"{template}/volumes/{volume_index}"},
        {"op": "replace", "path": f"{selected}/volumeMounts/{mount_index}/name", "value": "trial-import-write"},
    ])
    return {**pod, "volumes": volumes}, {**app, "volumeMounts": mounts}


def app_patch(config, side, observed, container_name, artifact_import=False):
    local = config[side]
    if artifact_import and (side != "target" or container_name == IMPORTER_CONTAINER):
        raise ValueError("artifact import requires a separate container in the target Deployment")
    try:
        metadata = observed["metadata"]
        pod = observed["spec"]["template"]["spec"]
        containers = pod["containers"]
        matches_container = [index for index, item in enumerate(containers) if item["name"] == container_name]
        if len(matches_container) != 1:
            raise ValueError("expected exactly one application container with the selected name")
        index = matches_container[0]
        container = containers[index]
        if (observed["apiVersion"] != "apps/v1" or observed["kind"] != "Deployment"
                or metadata["namespace"] != local["namespace"] or not dns_name(metadata["name"])
                or not matches(metadata["uid"], UUID) or not isinstance(metadata["resourceVersion"], str)
                or not metadata["resourceVersion"] or metadata.get("deletionTimestamp")
                or pod["serviceAccountName"] != local["service_account"]
                or pod.get("automountServiceAccountToken") is False or container["image"] != local["image"]):
            raise ValueError("observed Deployment namespace, service account or pinned image differs")
        activation = local.get("runtime_activation")
        if activation and (metadata["name"], metadata["uid"], container_name) != (
            activation["deployment"], activation["uid"], activation["container"]
        ):
            raise ValueError("observed Deployment differs from the registered runtime activation target")
        receiver = None
        collector = None
        pro_runtime, pro_registration = pro_history_registration(config["source"])
        target_pro_home = history_workspace_home(pro_runtime, pro_registration) if side == "target" and pro_registration else None
        source_workspace = None
        history_mount = None
        if artifact_import:
            if pod.get("securityContext", {}).get("fsGroup") != local["prepare"]["volume_group"] or (
                pod.get("hostPID") or pod.get("shareProcessNamespace")
            ):
                raise ValueError("artifact import expects the registered Pod fsGroup and separate process namespaces")
            import_volumes, socket_mount, socket_env, receiver = artifact_import_materials(local)
        if side == "source" and "hermes_history" in local:
            if (container_name == HERMES_SOURCE_CONTAINER or pod.get("securityContext", {}).get("fsGroup") != local["prepare"]["volume_group"] or
                    pod.get("hostPID") or pod.get("shareProcessNamespace")):
                raise ValueError("Hermes capture expects the registered Pod fsGroup and a separate process namespace")
            source_workspace = HERMES_SOURCE_WORKSPACE
            workspace_volumes = {v["name"] for v in pod.get("volumes", [])
                                 if v.get("persistentVolumeClaim", {}).get("claimName") == local["workspace_claim"]}
            if "workspace_files" in local and workspace_volumes == {SOURCE_WORKSPACE_SELECTION}:
                source_workspace = SOURCE_WORKSPACE_SELECTION
            legacy_socket = {"name": "trial-hermes-socket", "mountPath": APP_MATERIALS + "/hermes-source", "readOnly": True}
            socket_dir = legacy_socket["mountPath"] if legacy_socket in container.get("volumeMounts", []) else HERMES_SOURCE_SOCKET_DIR
            history_volumes, history_mount, history_env, collector = hermes_history_materials(
                local, local["hermes_history"], source_workspace, socket_dir, source=True)
        hermes = config["source"].get("hermes_history", {})
        if side == "target" and "pro_source_claim" in hermes:
            if (container_name == "trial-hermes-target" or pod.get("securityContext", {}).get("fsGroup") != local["prepare"]["volume_group"] or
                    pod.get("hostPID") or pod.get("shareProcessNamespace") or pod.get("hostNetwork")):
                raise ValueError("Hermes Pro restore expects the registered Pod fsGroup and isolated processes and networking")
            history_volumes, history_mount, history_env, collector = hermes_history_materials(
                local, hermes, "trial-app-workspace", HERMES_TARGET_SOCKET_DIR, source=False)
        if "native_history" in config["source"]:
            runtime = config["source"]["native_history"]["runtime"]
            prefix = "trial-" + runtime
            if (container_name == prefix + "-history" or pod.get("securityContext", {}).get("fsGroup") != local["prepare"]["volume_group"] or
                    pod.get("hostPID") or pod.get("shareProcessNamespace") or pod.get("hostNetwork")):
                raise ValueError("native history expects the registered Pod fsGroup and isolated processes and networking")
            if side == "source":
                workspace_volumes = {v["name"] for v in pod.get("volumes", [])
                                     if v.get("persistentVolumeClaim", {}).get("claimName") == local["workspace_claim"]}
                source_workspace = (SOURCE_WORKSPACE_SELECTION if workspace_volumes == {SOURCE_WORKSPACE_SELECTION}
                                    else prefix + "-source-workspace")
            native_workspace = source_workspace if side == "source" else "trial-app-workspace"
            history_volumes, history_mount, history_env, collector = native_history_materials(config, side, native_workspace)
        volumes, mounts, env = app_materials(config, side, source_workspace, artifact_import, target_pro_home)
        if side == "source" and (collector is not None or "workspace_files" in local or registered_teams(local) or
                                 "lite_site_snapshot_uid" in local):
            restricted = {item["name"] for item in history_volumes} if collector is not None else set()
            if "team_backups" in local:
                restricted.add("trial-team-source")
            if "lite_site_snapshot_uid" in local:
                restricted.add("trial-lite-source")
            workspace_names = {item["name"] for item in pod.get("volumes", [])
                               if item.get("persistentVolumeClaim", {}).get("claimName") == local["workspace_claim"]}
            for item in containers + pod.get("initContainers", []):
                if collector is not None and item == collector and any(item is candidate for candidate in containers):
                    continue
                for mount in item.get("volumeMounts", []):
                    allowed_app_mount = item is container and (mount == history_mount or mount in mounts)
                    if (mount["name"] in restricted and not allowed_app_mount or
                            mount["name"] in workspace_names and mount.get("readOnly") is not True):
                        raise ValueError("observed source Deployment exposes writable snapshot or private collector mounts")
                if any(device["name"] in restricted | workspace_names for device in item.get("volumeDevices", [])):
                    raise ValueError("observed source Deployment exposes the workspace or collector volume as a block device")
        if side == "target":
            archive_names = {item["name"] for item in pod.get("volumes", [])
                             if item.get("persistentVolumeClaim", {}).get("claimName") == local["artifact_claim"]}
            skill_hub_names = {"trial-skill-hub"} if "skill_hub_claim" in local else set()
            if skill_hub_names and any(
                    item.get("persistentVolumeClaim", {}).get("claimName") == local["skill_hub_claim"]
                    and item["name"] not in skill_hub_names for item in pod.get("volumes", [])):
                raise ValueError("observed target Deployment declares the Skill Hub claim under another volume name")
            pro_workspace_names = {"trial-app-workspace"} if target_pro_home else set()
            if target_pro_home and any(v.get("persistentVolumeClaim", {}).get("claimName") == local["workspace_claim"] and
                                         v["name"] not in pro_workspace_names for v in pod.get("volumes", [])):
                raise ValueError("observed target Deployment declares the Pro claim under another volume name")
            if artifact_import and archive_names - {"trial-app-archive", "trial-import-write"}:
                raise ValueError("observed target Deployment declares the import claim under another volume name")
            for item in containers + pod.get("initContainers", []):
                if (any(mount["name"] in skill_hub_names and not (item is container and mount in mounts)
                        for mount in item.get("volumeMounts", [])) or
                        any(device["name"] in skill_hub_names for device in item.get("volumeDevices", []))):
                    raise ValueError("observed target Deployment exposes the Skill Hub volume outside the registered app mount")
                if receiver is not None and item == receiver and any(item is candidate for candidate in containers):
                    continue
                if collector is not None and item != collector:
                    restricted = {volume["name"] for volume in history_volumes}
                    if (any(mount["name"] in restricted and not (item is container and mount == history_mount)
                            for mount in item.get("volumeMounts", [])) or
                            any(device["name"] in restricted for device in item.get("volumeDevices", []))):
                        raise ValueError("observed target Deployment exposes private history mounts")
                if item is not collector and any(mount["name"] in pro_workspace_names and
                                                 not (item is container and mount in mounts)
                                                 for mount in item.get("volumeMounts", [])):
                    raise ValueError("observed target Deployment exposes the Pro workspace to another mount")
                if any(device["name"] in pro_workspace_names for device in item.get("volumeDevices", [])):
                    raise ValueError("observed target Deployment exposes the Pro workspace as a block device")
                if artifact_import and any(mount["name"] in {"trial-import-socket", "trial-import-write", "trial-app-archive"}
                                           for mount in item.get("volumeMounts", []) if item is not container):
                    raise ValueError("observed target Deployment exposes import materials to another container")
                if any(mount["name"] in archive_names and mount.get("readOnly") is not True
                       for mount in item.get("volumeMounts", [])):
                    raise ValueError("observed target Deployment has a writable import mount")
                if any(device["name"] in archive_names for device in item.get("volumeDevices", [])):
                    raise ValueError("observed target Deployment exposes the import claim as a block device")
        if artifact_import:
            volumes.extend(import_volumes)
            mounts.append(socket_mount)
            env.append(socket_env)
        if collector is not None:
            volumes.extend(history_volumes)
            mounts.append(history_mount)
            env.extend(history_env)
        instance_workers = []
        if config.get("instance_contents"):
            more_volumes, more_mounts, more_env, instance_workers = instance_content_materials(config, side, pod, container, mounts)
            volumes.extend(more_volumes)
            mounts.extend(more_mounts)
            env.extend(more_env)
        template = "/spec/template/spec"
        selected = f"{template}/containers/{index}"
        identities = {
            "/metadata/name": metadata["name"], "/metadata/namespace": metadata["namespace"],
            "/metadata/uid": metadata["uid"], "/metadata/resourceVersion": metadata["resourceVersion"],
            template + "/serviceAccountName": local["service_account"],
            selected + "/name": container_name, selected + "/image": local["image"],
        }
        patch = [{"op": "test", "path": path, "value": value} for path, value in identities.items()]
        security = pod.get("securityContext") or {}
        if (side == "target" and "lite_site_snapshot_uid" in config["source"] and security.get("fsGroup") is not None
                and security.get("fsGroupChangePolicy") != "OnRootMismatch"):
            # A remount must preserve restored workspace ownership and modes.
            patch.append({"op": "add", "path": template + "/securityContext/fsGroupChangePolicy",
                          "value": "OnRootMismatch"})
        if artifact_import and "trial-app-archive" in archive_names:
            pod, container = replace_legacy_target_archive(patch, pod, container, template, selected, local["artifact_claim"])
        patch_list(patch, pod, "volumes", template + "/volumes", volumes, "name")
        patch_list(patch, container, "volumeMounts", selected + "/volumeMounts", mounts, "mountPath")
        patch_list(patch, container, "env", selected + "/env", env, "name")
        if receiver is not None:
            patch_list(patch, pod, "containers", template + "/containers", [receiver], "name")
        if collector is not None:
            patch_list(patch, pod, "containers", template + "/containers", [collector], "name")
        if instance_workers:
            patch_list(patch, pod, "containers", template + "/containers", instance_workers, "name")
        return patch
    except (AttributeError, IndexError, KeyError, TypeError) as exc:
        raise ValueError("invalid observed application Deployment") from exc


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", required=True, help="approved registration JSON with resource references")
    parser.add_argument("--side", required=True, choices=("source", "target"))
    modes = parser.add_subparsers(dest="operation", required=True)
    modes.add_parser("placeholders", help="render empty named Secrets for first-time creation")
    modes.add_parser("render", help="render the suspended Job and its scoped roles")
    modes.add_parser("hermes-source-script", help="render the immutable ConfigMap for the registered Hermes collector")
    modes.add_parser("hermes-target-script", help="render the immutable ConfigMap for the registered Hermes Pro restorer")
    modes.add_parser("native-history-script", help="render the immutable native history ConfigMap")
    modes.add_parser("instance-content-scripts", help="render the registered instance adapter ConfigMaps")
    profile = modes.add_parser("profile", help="bind the ConfigMap to the observed Kubernetes Job")
    profile.add_argument("--job", required=True, help="observed Job JSON path or - for stdin")
    app = modes.add_parser("app-patch", help="render a JSON patch for the observed application Deployment")
    app.add_argument("--deployment", required=True, help="observed Deployment JSON path or - for stdin")
    app.add_argument("--container", required=True, help="name of the application container in the Deployment")
    app.add_argument("--artifact-import", action="store_true", help="install the private upload receiver in an isolated target")
    args = parser.parse_args()
    try:
        if args.config == "-":
            raise ValueError("use a file for the registration configuration")
        config = load_json(args.config)
        validate(config)
        if args.operation == "render":
            output = registration_manifests(config, args.side)
        else:
            if args.operation == "placeholders":
                data = placeholders(config, args.side)
            elif args.operation == "hermes-source-script":
                data = hermes_source_script(config[args.side])
            elif args.operation == "hermes-target-script":
                hermes = config["source"].get("hermes_history", {})
                if args.side != "target" or "pro_source_claim" not in hermes:
                    raise ValueError("Hermes Pro restore is not registered on the target")
                data = hermes_history_script(config["target"], hermes)
            elif args.operation == "native-history-script":
                data = native_history_script(config, args.side)
            elif args.operation == "instance-content-scripts":
                data = instance_content_scripts(config, args.side)
            elif args.operation == "profile":
                data = bind_profile(config, args.side, load_json(args.job))
            else:
                data = app_patch(config, args.side, load_json(args.deployment), args.container, args.artifact_import)
            output = json.dumps(data, indent=2) + "\n"
    except (OSError, ValueError) as exc:
        parser.exit(2, f"trial registration: {exc}\n")
    sys.stdout.write(output)


if __name__ == "__main__":
    main()
