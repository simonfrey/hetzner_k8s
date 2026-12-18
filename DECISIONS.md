# Decisions

## 2026-11-07: kwatch v1.1.0 and readable Telegram alerts

**Problem:** kwatch v0.10.3's Telegram provider builds its JSON with `Sprintf` and no escaping (any quote/newline in pod logs makes the request invalid, so alerts are dropped) and sends Slack syntax (`:tada:`, `<url|text>`) that Telegram shows raw. Alertmanager's default Telegram message is a dense label dump.

**kwatch → v1.1.0** (user's call). Notable upstream changes: license is now ELv2 (source-available, Community/Pro editions); weekly anonymous usage stats; credentials only via `${file:/path}`; Lease-based single writer (Deployment uses RollingUpdate maxSurge 0 instead of upstream Recreate: server-side apply keeps the live rollingUpdate defaults, which the API rejects with Recreate); state dir (PVC upstream); upstream default RBAC is list/watch on `*/*`.
- `gitops/apps/kwatch/configmap.yaml`: config now in git (no secrets in it). `telemetry.enabled: false`, `upgrader.disableUpdateCheck: true`, `watch.secrets: false`, `image-watcher` silenced, Telegram token/chatId from `${file:/secrets/...}`.
- `gitops/apps/kwatch/rbac.yaml`: the chart's least-privilege list without Secrets, and without RBAC/CRD/CSR kinds (webhook configurations added after v1.1.0 retried their watches forever); plus the leader-election and restart-evidence Roles. Skipped: Pro license Role/Secret (Community, no key) and the kube-system control-plane-leases Role (Talos control plane is not a kwatch concern here).
- `gitops/apps/kwatch/deployment.yaml`: v1.1.0 pod spec (non-root, read-only rootfs, health probes, Recreate). Data dir is an `emptyDir`, not a PVC: a Hetzner volume would pin kwatch to one location (same reason Grafana is stateless). Open incidents may be re-announced after a restart.
- `scripts/create-alerting-secrets.sh`: kwatch now gets `kwatch/kwatch-telegram` (token, chat-id). Credentials are also stored in `monitoring/telegram-credentials`, so re-runs after template edits need no env vars.

**Alertmanager message:** custom HTML `message` in `scripts/alerting/alertmanager.yaml.tmpl`: status emoji + severity + alert name, namespace/pod/PVC/node, description (or summary), runbook link; label/annotation text passed through `html` so Telegram's parser never rejects a message.

## 2026-11-07: Replace Pushover with Telegram for alerting; fix kwatch crash loop

**Problem:** The Plausible ClickHouse disk-full incident (below) did fire `KubePersistentVolumeFillingUp` (critical) and `KubePodCrashLooping`, and Alertmanager delivered them to Pushover without errors (496 notifications in 7 days) — but Pushover is no longer used, so nobody saw them. kwatch had crash-looped 21,655 times: its Terraform-rendered config set `ignoreContainerNames` to a string, while kwatch expects a list, so it never ran.

**Decision:** Telegram bot for both Alertmanager (native `telegram_configs`) and kwatch (native `alert.telegram`). Free, no SMTP account needed. Pushover removed entirely.

**Secrets:** Alertmanager's `chat_id` must be an inline integer (no `_file` variant in v0.28), and the repo is public, so the whole Alertmanager config is a manually created secret instead of chart values. The user chose a documented manual secret over Terraform variables. Routes stay versioned as a template:
- `scripts/alerting/alertmanager.yaml.tmpl`, `scripts/alerting/kwatch-config.yaml.tmpl` — templates with `${TELEGRAM_BOT_TOKEN}`/`${TELEGRAM_CHAT_ID}`
- `scripts/create-alerting-secrets.sh` — renders them into `monitoring/alertmanager-config` and `kwatch/kwatch-config` (one-time per cluster, README step 5b; `post-deploy.sh` warns if missing)

**Changes:**
- `gitops/apps/monitoring/values.yaml`: `alertmanager.spec.configSecret: alertmanager-config`; removed inline config and the pushover secret mount
- `gitops/apps/kwatch/deployment.yaml`: config from secret `kwatch-config` instead of the Terraform ConfigMap; `ignoreContainerNames` is now a list
- `argocd.tf` / `variables.tf`: removed `kubernetes_config_map.kwatch`, `kubernetes_secret.alertmanager_pushover`, and the `pushover_*` variables

## 2026-11-07: Plausible event tracking 503s — ClickHouse disk full of system logs

**Problem:** `POST https://p.tools.simon-frey.com/api/event` intermittently returned `503 no available server` (shown in the browser as a missing CORS header). `script.js` appeared fine only because browsers cache it for 24h. Plausible had restarted 975 times: every flush of its in-memory event/session write buffer failed with ClickHouse `NOT_ENOUGH_SPACE`, the buffer GenServer crashed, and eventually the whole app exited. While it restarted Traefik had no endpoint (503), and each crash also dropped the buffered events.

**Root cause:** The 10Gi ClickHouse volume was 100% full. Plausible data was 5.7 MiB; ClickHouse's own `system.*` log tables were 7.7 GiB (`asynchronous_metric_log`, `metric_log`, `text_log`, `trace_log`, ...). The unpinned `clickhouse/clickhouse-server:latest` image (pull policy Always) upgraded several times; each log-table schema change renames the old table to `<name>_N` and never drops it.

**Fix:**
- `gitops/apps/plausible/clickhouse.yaml`: `configuration.files` adds `config.d/plausible-logs.xml` (modelled on Plausible CE's `clickhouse/logs.xml`): `query_log` kept with a 7-day TTL, all other system logs removed. Image pinned to `26.10.3.7` (the running version; data can't be downgraded) via a podTemplate with requests/limits. Reconcile-trigger bumped to 8.
- `gitops/root-app/templates/plausible.yaml`: resource requests/limits so the ingest pod is no longer BestEffort. Still a single replica: CE keeps sessions in node memory, so multiple replicas would split sessions.
- One-off on the live cluster: dropped the orphaned `system.*_N` tables and the now-disabled log tables to free the disk (only system tables, the `plausible` database was untouched). A fresh setup never needs this because the config is present from the start.

## 2026-05-27: Fix liveness probe killing Claude Code pod (exit code 137)

**Problem:** The liveness probe used `pgrep -x sleep` but `procps` (which provides `pgrep`) was not installed in the container image. Every 30s the probe failed with "pgrep: not found", and after 3 failures Kubernetes sent SIGKILL to the container (exit code 137). This caused the pod to restart repeatedly, killing active Claude sessions.

**Fix:**
- Changed liveness probe to `kill -0 1` (shell builtin, checks PID 1 is alive — no external tools needed)
- Added `procps` package to the Dockerfile for future tooling needs

## 2026-03-11: Add CLICKHOUSE_PASSWORD to plausible-credentials secret

**Problem:** Plausible's `init-database` init container expects a `CLICKHOUSE_PASSWORD` key in the `plausible-credentials` secret. The key was previously removed, but the pascaliske/plausible Helm chart (v2.0.0) still references it.

**Fix:** Added `CLICKHOUSE_PASSWORD = ""` (empty string) to the secret in `argocd.tf`. This matches the ClickHouse config which uses an empty password.

## 2026-03-09: Replace Helm-based ClickHouse operator with kubectl manifest

**Problem:** The Altinity ClickHouse Helm chart (v0.26.0) deployed the operator pod with correct RBAC, but it never reconciled the ClickHouseInstallation CR. Root cause unclear — likely a bug in the Helm chart's controller setup.

**Fix:** Replaced with the upstream `clickhouse-operator-install-bundle.yaml` manifest from the Altinity GitHub repo, stored in `gitops/apps/clickhouse-operator/`. The ArgoCD app now uses a directory source instead of Helm. The manifest installs into `kube-system` namespace (upstream default).

## 2026-03-09: Deploy Plausible Analytics CE with database operators

**Goal:** Self-hosted privacy-focused analytics at `p.tools.simon-frey.com`.

**Stack:** Plausible CE (pascaliske Helm chart) + Zalando Postgres Operator + Altinity ClickHouse Operator.

**Why operators over StatefulSets:** Operators handle lifecycle management (backups, failover, upgrades) for databases. Even for single-instance setups, they provide proper schema management and credential rotation.

**Connection string pattern:** Kubernetes `$(VAR)` env var substitution to build `DATABASE_URL` from the operator-generated postgres password secret, avoiding Terraform dependency on operator-generated credentials.

## 2026-03-06: Remove CPU limit on vmagent to fix CPUThrottlingHigh alert

**Problem:** CPUThrottlingHigh alert firing for vmagent (38.75% throttling). The vm-operator applies a default CPU limit of 200m even when not explicitly set in values.yaml.

**Fix:** Explicitly set vmagent resource limits with only a memory limit (no CPU limit) in `gitops/apps/monitoring/values.yaml`. This follows the same pattern as commit `a490144` which removed CPU limits on other throttled resources.

**KubeAPIErrorBudgetBurn:** Also observed this alert — caused by transient post-deploy issues (etcd connection errors, vm-operator webhook TLS cert regeneration, metrics-server API unavailability). These are expected to self-resolve after cluster stabilization.

## 2026-02-12: Fix Windows Server 2022 KubeVirt VM configuration

**Problem:** Windows Server 2022 VM boots in KubeVirt but hangs at "click to continue" on VNC — the Windows installer never starts.

**Root causes identified:**
1. **ISO mounted as `disk` instead of `cdrom`** — Windows Setup doesn't recognize the installation media when mounted as a regular disk. Changed to `cdrom` device type.
2. **Missing SMM feature for UEFI** — The VM uses EFI boot but didn't enable System Management Mode (SMM), required by the official Windows 2022 KubeVirt template. Added `smm: {}`.
3. **Incomplete Hyper-V enlightenments** — Only had `relaxed`, `vapic`, `spinlocks`. Added: `frequencies`, `ipi`, `reenlightenment`, `reset`, `runtime`, `synic`, `tlbflush`, `vpindex` (per official template).
4. **Missing clock/timer configuration** — No timer config existed. Added HPET (disabled), Hyper-V timer, PIT (delay), RTC (catchup) with UTC clock. Especially important under software emulation where timing is degraded.

**Additional cleanup:**
- Removed `kvm`/`kvm_amd` kernel module loading and udev rules from kubevirt_worker Talos config — Hetzner Cloud does not support nested virtualization even on CCX dedicated vCPU instances. These modules had no effect.
- `useEmulation: true` in `kubevirt-cr.yaml` remains correct and required for Hetzner Cloud.

**Expected behavior after fix:** Windows Setup should start automatically via Autounattend.xml. Installation takes ~1-2 hours under software emulation (normal for Hetzner Cloud without KVM).

## 2026-02-13: Switch Windows VM to BIOS boot and fix ISO loading

**Problem:** Windows ISO never boots — VNC shows "no installation medium found" then "no bootable device found".

**Root causes identified:**
1. **CDI upload mangles ISOs** — `virtctl image-upload` with CDI DataVolumes treats ISOs as disk images and converts/resizes them (4.8G ISO became 7G raw file), corrupting the ISO 9660 structure. Replaced CDI DataVolume with a plain PVC and `kubectl cp` to copy the ISO byte-for-byte.
2. **OVMF (UEFI) cannot boot SATA CDROM under TCG software emulation** — Even with a valid EFI-bootable ISO (`/efi/boot/bootx64.efi` present, checksums verified), OVMF fails to find bootable media on the SATA CDROM when running under QEMU TCG (`-accel tcg`). Likely an AHCI timeout issue under software emulation. Switched to BIOS boot (SeaBIOS) which uses El Torito boot and works correctly.

**Changes made:**
- `windows-vm.yaml`: Replaced CDI DataVolume with plain PVC, added `firmware.bootloader.bios`, removed `firmware.bootloader.efi` and `smm` feature, swapped boot order (ISO=1, OS disk=2), changed volume reference from `dataVolume` to `persistentVolumeClaim`.
- `windows-sysprep.yaml`: Changed partition scheme from GPT/EFI (EFI+MSR+Primary) to MBR/BIOS (System Reserved+Primary) since BIOS boot requires MBR partitioning. Install target changed from partition 3 to partition 2.
- `post-deploy.sh`: Replaced `virtctl image-upload` (CDI upload proxy + port-forward) with `kubectl cp` via temporary iso-loader pod. Script now stops VM, copies ISO directly into PVC as `disk.img`, verifies byte count, then restarts VM.

## 2026-02-13: Switch ISO CDROM from SATA to virtio-scsi + wipe OS disk

**Problem:** Two issues blocking Windows installation:
1. **Error 0xc00000e9 (I/O error)** — Windows Boot Manager fails with "An unexpected I/O error has occurred" while loading `boot.wim` from the SATA CDROM. The AHCI/SATA controller emulation under QEMU TCG is unreliable for large sequential reads.
2. **GPT partition table leftover** — The OS disk PVC retained a GPT partition table from previous EFI boot attempts, causing "Der ausgewählte Datenträger entspricht dem GPT-Partitionsstil" when Windows Setup tries MBR partitioning in BIOS mode.

**Changes made:**
- `windows-vm.yaml`: Changed ISO CDROM bus from `sata` to `scsi` (virtio-scsi). Virtio-scsi is paravirtualized — bypasses the AHCI controller entirely, avoiding TCG timeout issues. SeaBIOS has a built-in virtio-scsi driver. Kept virtio-drivers and sysprep CDROMs on SATA (small reads, no timeout issue).
- `windows-sysprep.yaml`: Added `vioscsi\2k22\amd64` driver paths for D:\, E:\, F:\ in PnpCustomizationsWinPE. After SeaBIOS boots WinPE from the virtio-scsi CDROM, WinPE needs the vioscsi Windows driver to access the ISO for `install.wim`. The virtio-container-disk already includes these drivers.
- `post-deploy.sh`: Added `windows-os-disk` PVC as second volume mount in iso-loader pod. After ISO copy, wipes first 1MB of OS disk with `dd if=/dev/zero` to clear any leftover GPT/MBR partition table. Updated mount paths (`/mnt/iso`, `/mnt/os-disk`) and added wait for os-disk PVC to be Bound.

## 2026-02-18: Migrate from shell-script deployment to ArgoCD GitOps

**Problem:** The cluster was deployed via `terraform apply` (infrastructure) followed by `scripts/post-deploy.sh` — a 686-line shell script that sequentially installs 10+ components via helm/kubectl. This approach is fragile (no retries on transient failures), has no drift detection, no self-healing, requires manual re-runs, and makes it hard to track what's deployed vs. what should be.

**Decision:** Migrate to ArgoCD-based GitOps using the app-of-apps pattern with sync waves for ordering.

**Architecture:**
- **Terraform** bootstraps the minimum required before ArgoCD can function: Cilium CNI (nodes are NotReady without it) and ArgoCD itself, plus secrets/ConfigMaps that contain Terraform-generated values (passwords, tokens, cloud-init configs)
- **ArgoCD** manages everything else from the `gitops/` directory in git: CCM, CSI, metrics-server, Traefik, cert-manager, cert-issuers, KubeVirt, CDI, Windows VM, cluster autoscaler, and optionally monitoring
- Sync waves (-5 through 5) enforce installation order
- `ServerSideApply=true` used for operator apps (KubeVirt, CDI) whose CRDs exceed the annotation size limit
- Multi-source used for monitoring (upstream Helm chart + local values file)

**Secret handling:** Passwords are generated by `random_password` in Terraform and stored in Terraform state. Terraform creates `kubernetes_secret` and `kubernetes_config_map` resources that ArgoCD-managed apps reference. This keeps secrets out of git while allowing ArgoCD to manage the workloads.

**Changes made:**
- `main.tf`: Added `helm`, `kubernetes`, `random` providers configured via Talos kubeconfig
- `variables.tf`: Added `git_repo_url`, `git_target_revision`, `enable_monitoring`, `enable_windows_vm`
- `argocd.tf` (new): Cilium + ArgoCD helm_release, random_password resources, namespace/secret/configmap resources, root Application
- `templates/` (new): `autounattend.xml.tftpl`, `user-mapping.xml.tftpl` — extracted from manifests with Terraform variable interpolation
- `outputs.tf`: Added password outputs, ArgoCD admin password command, updated summary
- `gitops/root-app/`: App-of-apps Helm chart with 13 ArgoCD Application templates
- `gitops/apps/`: Individual app directories (cert-issuers, kubevirt-operator, kubevirt-cr, cdi-operator, cdi-cr, windows, autoscaler, monitoring)
- `scripts/post-deploy.sh`: Simplified to ~50 lines (kubeconfig fetch + status display)
- `scripts/copy-windows-iso.sh` (new): Extracted ISO copy logic for manual use
- Old manifests in `manifests/` deleted (migrated to `gitops/apps/`)

## 2026-02-18: Fix ArgoCD Helm release pre-install timeout

**Problem:** `helm_release.argocd` times out after 10 minutes with `failed pre-install: timed out waiting for the condition`. The argo-cd Helm chart (v7.8.13) has a `redis-secret-init` pre-install hook Job. The Job pod fails with `FailedScheduling: 0/3 nodes are available: 3 node(s) had untolerated taint(s)`.

**Root cause (1 — scheduling):** All nodes have the `node.cloudprovider.kubernetes.io/uninitialized=true:NoSchedule` taint, added by Kubernetes when a cloud provider is configured. This taint is removed by the Hetzner Cloud Controller Manager (CCM), but CCM is deployed by ArgoCD — creating a chicken-and-egg problem. ArgoCD only tolerated `node-role.kubernetes.io/control-plane`, not the cloud-provider taint.

**Root cause (2 — DNS readiness):** After Cilium reports Ready, CoreDNS may still be starting. Without DNS, image pulls from external registries (`quay.io`) would fail.

**Fix:**
1. Added `node.cloudprovider.kubernetes.io/uninitialized` toleration to ArgoCD's `global.tolerations` (via `values = [yamlencode(...)]` for clean YAML array syntax with two tolerations)
2. Added `null_resource.wait_for_coredns` between Cilium and ArgoCD that polls CoreDNS deployment readiness (up to 5 minutes) before allowing ArgoCD install to proceed

## 2026-02-18: Fix KubeVirt operator ArgoCD ComparisonError

**Problem:** The kubevirt-operator ArgoCD Application fails with `ComparisonError: Failed to compare desired state to live state: failed to calculate diff: error calculating structured merge diff: error building typed value from live resource: .status.terminatingReplicas: field not declared in schema`.

**Root cause:** The Application uses `ServerSideApply=true` (needed because the KubeVirt CRD exceeds the `last-applied-configuration` annotation size limit). ArgoCD's client-side structured merge diff tries to build typed values from live resources using the CRD's OpenAPI schema. The KubeVirt operator writes `.status.terminatingReplicas` at runtime, but this field isn't declared in the CRD schema shipped in v1.7.0. The diff fails before it can even compare.

**Fix:** Added `ServerSideDiff=true` to the kubevirt-operator Application's syncOptions. This delegates diff calculation to the Kubernetes API server, which handles unknown/unstructured status fields correctly. This is the recommended complement to `ServerSideApply=true` per ArgoCD docs.

## 2026-02-18: Automate Windows ISO copy in Terraform apply

**Problem:** After the GitOps migration, the Windows VM has `runStrategy: Always` so ArgoCD starts it immediately at sync wave 3 — but the ISO PVC is empty. The ISO copy (`scripts/copy-windows-iso.sh`) was a manual step that's easy to miss. Since the project policy is "terraform destroy and setup from 0", the ISO PVC is always empty after a fresh deploy.

**Fix:**
1. Added `null_resource.copy_windows_iso` in `argocd.tf` that runs `scripts/copy-windows-iso.sh` after the ArgoCD root application is deployed, gated by `var.enable_windows_vm`. The provisioner writes `.kubeconfig` from `talos_cluster_kubeconfig` (with server address rewritten for the WireGuard tunnel) before invoking the script.
2. Changed `runStrategy` from `Always` to `Stopped` in `gitops/apps/windows/templates/vm.yaml` so the VM doesn't boot with an empty ISO PVC. The `copy-windows-iso.sh` script already patches it back to `Always` after the ISO is copied (line 122).

This makes `terraform apply` fully self-contained — no manual post-deploy step needed for the Windows ISO.

## 2026-02-19: Remove background progress monitor from ISO copy script

**Problem:** `copy-windows-iso.sh` gets stuck at ~7% during ISO upload. The background subshell runs `kubectl exec` every 30s to check file size on the pod, which interferes with the concurrent `kubectl cp` SPDY connection to the same pod/container.

**Attempted fix:** Replaced `kubectl cp` with `pv | kubectl exec -i -- cat > file` foreground pipe. Failed — raw stdin piping of ~5GB through `kubectl exec` causes immediate SPDY/WebSocket connection reset ("broken pipe" / "connection reset by peer"). The API server connection isn't designed for large raw binary transfers via exec stdin.

**Fix:** Removed the background progress monitor entirely and kept plain `kubectl cp` (which uses tar internally and handles large file streaming correctly). The transfer itself was never the problem — only the competing `kubectl exec` calls from the background monitor caused the stall.

## 2026-02-20: Flip boot order so Windows boots from disk after installation

**Problem:** After Windows Server 2022 installs successfully and reboots, the VM gets stuck at "Press any key to boot from CD/DVD... No operating system found." SeaBIOS tries the ISO CDROM first (bootOrder: 1) and fails to fall through to the virtio OS disk (bootOrder: 2).

**Fix:** Swapped boot order in `gitops/apps/windows/templates/vm.yaml`: OS disk is now bootOrder: 1, ISO is bootOrder: 2. After installation, the VM boots directly from the hard drive. The ISO remains available as a fallback but is no longer tried first.

## 2026-02-24: Disable KubeVirt worker node and Windows VM (cost savings)

**Change:** Set `enable_windows_vm` default to `false` and added `count = var.enable_windows_vm ? 1 : 0` to the `hcloud_server.kubevirt_worker` resource. The dedicated CCX instance for KubeVirt is expensive and not currently needed. All Windows VM related resources (namespace, secrets, configmaps, ISO copy) were already gated behind `enable_windows_vm`. To re-enable, set `enable_windows_vm = true` in `terraform.tfvars`.

## 2026-03-03: Host simon-frey.com on Kubernetes

**Decision:** Deploy simon-frey.com as three services in the `simon-frey-com` namespace, managed via ArgoCD:

1. **Main site** — Apache+PHP with git-sync sidecar cloning the private `simonfrey/simon-frey.com` repo. Auto-updates within 60s of git push.
2. **WordPress blog** at `/blog` — WordPress 6 + MySQL 8.0 with persistent storage. DB restore is a one-time manual step.
3. **MinIO file storage** at `/files` — S3-compatible storage with anonymous read on a `public` bucket. Admin console on `files-admin.simon-frey.com`.

**Key design choices:**
- **git-sync sidecar** instead of CI/CD image builds — simpler, no registry needed, instant updates for a PHP site
- **SSH deploy key** generated by Terraform — ArgoCD and git-sync both use it to access the private repo
- **Traefik path-based routing** — single Ingress for main+blog, separate Ingress for `/files` with `replacePathRegex` middleware to rewrite `/files/` → `/public/` (MinIO bucket name)
- **Feature flag** `enable_website` — gates all resources (namespace, secrets, ArgoCD apps) behind a variable, consistent with existing `enable_windows_vm` and `enable_monitoring` patterns
- **Passwords** — MySQL root/user and MinIO root passwords generated by Terraform `random_password`, stored in K8s secrets, never in git

**DNS requirement:** User must point `simon-frey.com` and `files-admin.simon-frey.com` A records to the Hetzner load balancer IP.

## 2026-02-18: Fix invalid KubeVirt RunStrategy "Stopped"

**Problem:** Windows VM shows "Boot failed: Could not read from CDROM (code 0005)". The ISO PVC was empty because the copy script never actually stopped the VM before copying.

**Root cause:** `Stopped` is not a valid KubeVirt RunStrategy — valid values are `Always`, `Halted`, `Manual`, `RerunOnFailure`. The copy script (line 39) used `runStrategy: Stopped` to halt the VM before copying the ISO. The KubeVirt webhook rejected the patch, but `|| true` silenced the error. The VM kept running with QEMU holding the empty PVC file open, so the copied ISO data was never seen by QEMU. Additionally, ArgoCD couldn't sync the VM manifest with `runStrategy: Stopped` (same webhook rejection).

**Fix:**
1. `gitops/apps/windows/templates/vm.yaml`: Changed `runStrategy` from `Stopped` to `Always` — the desired end state. ArgoCD syncs cleanly; the copy script patches it to `Halted` temporarily then back to `Always`.
2. `scripts/copy-windows-iso.sh`: Changed the stop patch from `Stopped` to `Halted` (valid KubeVirt value). The flow is now: halt VM → copy ISO → patch back to `Always` → VM restarts with ISO.

## 2026-03-05: Fix cluster autoscaler RBAC and worker management

**Problem:** Cluster autoscaler (v1.35.0) is completely broken — stuck in infinite RBAC error retry loops, never entering the main scaling loop. Zero scaling decisions are made.

**Root causes:**
1. **Missing RBAC permissions** — ClusterRole lacked `resource.k8s.io` (resourceclaims, resourceslices, deviceclasses, resourceclaimtemplates) and `storage.k8s.io/volumeattachments`, required by autoscaler v1.35.0. The informer watches fail immediately, preventing initialization.
2. **Terraform-managed static workers conflict with autoscaler** — `initial_worker_count = 2` creates 2 permanent workers via Terraform that the autoscaler can't scale down (would cause state drift).
3. **Location case mismatch** — `--nodes` flags used `NBG1`/`HEL1` (uppercase) but Hetzner API uses lowercase `nbg1`/`hel1`.

**Changes:**
- `gitops/apps/autoscaler/cluster-autoscaler.yaml`: Added RBAC rules for `resource.k8s.io` and `storage.k8s.io/volumeattachments`. Fixed location names to lowercase.
- `terraform.tfvars`: Changed `initial_worker_count` from 2 to 0 so the autoscaler fully manages worker lifecycle.
- `gitops/apps/autoscaler/cluster-autoscaler.yaml`: Reduced memory requests from 300Mi to 128Mi (limit 256Mi) so pod fits on cp-1 (cx23, 4GB RAM at 97% utilization).
- `gitops/apps/kubevirt-cr/kubevirt-cr.yaml`: Added `infra.nodePlacement` with `kubevirt=true` nodeSelector so KubeVirt infrastructure pods (virt-operator, virt-api, virt-controller ~685Mi) only run on dedicated kubevirt nodes, freeing memory on cp-1.

## 2026-03-05: Add kwatch for cluster monitoring with Pushover notifications

**Decision:** Deploy kwatch (v0.10.3) to monitor all namespaces, PVCs, and nodes. Notifications go to Pushover via their native webhook feature (no adapter needed).

**Architecture:**
- kwatch sends JSON payloads to a Pushover webhook URL
- Pushover extracts notification title/body using JSON selectors configured in the Pushover dashboard
- The webhook URL (contains secret token) is stored in a Terraform-managed ConfigMap, never committed to git

**Files created:**
- `gitops/apps/kwatch/` — namespace, RBAC, deployment manifests (no secrets)
- `gitops/root-app/templates/kwatch.yaml` — ArgoCD Application (sync-wave 5)
- `argocd.tf` — namespace + ConfigMap with webhook URL from `var.pushover_webhook_url`
- `variables.tf` — `pushover_webhook_url` variable (sensitive)

## 2026-03-05: Taint control-plane node to restrict scheduling

**Problem:** cp-1 (cx22, 4GB RAM) has no taint, so all pods — including application workloads (WordPress, MySQL, MinIO, simon-frey.com) — schedule there, causing memory pressure.

**Decision:** Taint cp-1 with `node-role.kubernetes.io/control-plane:NoSchedule` so only infrastructure services with explicit tolerations run there. Application pods become Pending until the cluster autoscaler provisions worker nodes.

**Changes:**
- `talos.tf`: Set `allowSchedulingOnControlPlanes = false` (Talos applies the standard control-plane taint)
- `gitops/root-app/templates/ccm.yaml`: Added control-plane + cloud-provider-uninitialized tolerations
- `gitops/root-app/templates/csi.yaml`: Added control-plane tolerations for controller and node components
- `gitops/root-app/templates/cert-manager.yaml`: Added control-plane tolerations for main, cainjector, and webhook
- `gitops/root-app/templates/metrics-server.yaml`: Added control-plane toleration

**Already configured (no changes needed):** ArgoCD (global.tolerations in argocd.tf), Traefik (traefik.yaml), cluster autoscaler (cluster-autoscaler.yaml), Cilium (DaemonSet tolerates all), CoreDNS (system component), KubeVirt/CDI (restricted to kubevirt=true nodes).

**Deployment order:** Sync ArgoCD apps first (tolerations), then apply taint (or let Terraform update Talos config).

## 2026-03-05: Add Prometheus Alertmanager with Pushover notifications

**Problem:** Alertmanager is deployed via kube-prometheus-stack but has no receivers configured — all ~100 default PrometheusRules (KubeNodeNotReady, KubePodCrashLooping, etc.) fire but go nowhere.

**Decision:** Configure Alertmanager's native pushover receiver to send notifications via Pushover. Credentials stored in a Terraform-managed Kubernetes secret, mounted into Alertmanager via `alertmanagerSpec.secrets`.

**Changes:**
- `variables.tf`: Added `pushover_user_key` and `pushover_api_token` variables (sensitive)
- `argocd.tf`: Added `kubernetes_secret.alertmanager_pushover` (gated by `enable_monitoring`)
- `gitops/apps/monitoring/values.yaml`: Added Alertmanager config with pushover receiver, null receiver for Watchdog/InfoInhibitor, and secret mount
- Credentials use `user_key_file`/`token_file` (file-based) so secrets never appear in the Alertmanager config YAML

## 2026-03-05: Gate KubeVirt and CDI behind enableWindows flag

**Problem:** KubeVirt and CDI pods are stuck Running on cp-1 despite nodePlacement changes (commit `6c1cba3`). The operators created new ReplicaSets with `kubevirt: "true"` nodeSelector, but new pods can't schedule (no kubevirt nodes exist when `enable_windows_vm=false`), so old pods on cp-1 are never terminated (rolling update deadlock).

**Root cause:** The 4 ArgoCD apps (kubevirt-operator, kubevirt-cr, cdi-operator, cdi-cr) are always deployed regardless of `enableWindows`. Only the windows VM app was gated. Additionally, virt-operator had `kubevirt: "true"` nodeSelector, preventing it from running on the control plane where it needs to be to manage KubeVirt CRs.

**Changes:**
- `gitops/root-app/templates/{kubevirt-operator,kubevirt-cr,cdi-operator,cdi-cr}.yaml`: Wrapped in `{{- if .Values.enableWindows }}` / `{{- end }}`, matching the existing pattern in `windows.yaml`. When `enableWindows=false`, ArgoCD prunes these Applications and their child resources.
- `gitops/apps/kubevirt-operator/kubevirt-operator.yaml`: Reverted virt-operator Deployment nodeSelector to just `kubernetes.io/os: linux` (removed `kubevirt: "true"`). Added control-plane and master tolerations so the operator can schedule on cp-1. Kept kubevirt toleration for when dedicated nodes exist.

## 2026-03-06: Fix worker NotReady — upgrade CP to cx33, add PDBs, move monitoring off CP

**Problem:** Worker node goes NotReady every ~30 min. Root cause: control plane (cx23, 2vCPU/4GB) is overloaded — kube-apiserver has 56 restarts, controller-manager 82, scheduler 81 in 15 days. When API server crashes, kubelet can't heartbeat → NotReady → website down.

**Changes (staged for zero website downtime):**

1. **PodDisruptionBudgets** for all website components (simon-frey-com-main, nginx-cache, wordpress, mysql) with `minAvailable: 1` — prevents autoscaler/drain from killing all pods simultaneously
2. **Autoscaler min nodes 0→1** — ensures at least one worker always exists
3. **Monitoring moved off control plane** — removed control-plane tolerations from vmsingle, vmagent, vmalert, alertmanager, grafana, VM operator (kept for node-exporter DaemonSet). Frees ~1.5GB RAM on CP
4. **Autoscaler skip-system-pods=true** — prevents autoscaler from draining nodes with system pods
5. **Worker nodes upgraded cx23→cx33** — autoscaler node groups changed to cx33 (more headroom for workloads)
6. **Control plane upgraded cx23→cx33** (8GB RAM) — new `cp_server_type` variable separates CP sizing from worker sizing. Requires `terraform apply` (CP recreation, ~2-3 min API downtime, website stays up via autonomous kubelet)

## 2026-03-06: Enable ServerSideApply globally for all ArgoCD apps

**Problem:** The monitoring ArgoCD app sync failed permanently (exhausted 5 retries) because 6 large prometheus-operator CRDs exceed the 262144-byte `kubectl.kubernetes.io/last-applied-configuration` annotation limit. Without these CRDs, no Prometheus or Alertmanager pods are created.

**Decision:** Enable `ServerSideApply=true` globally for all ArgoCD apps, not just the ones with known large CRDs. SSA avoids the annotation size limit entirely and is the recommended approach per ArgoCD docs.

**Changes:**
- `gitops/root-app/templates/_helpers.tpl`: Added `syncOptions: [ServerSideApply=true]` to the shared syncPolicy helper (covers 10+ apps using the helper)
- `gitops/root-app/templates/cert-manager.yaml`: Added `ServerSideApply=true` to inline syncOptions
- `gitops/root-app/templates/traefik.yaml`: Added `ServerSideApply=true` to inline syncOptions
- Already had SSA: monitoring.yaml, kubevirt-operator.yaml, cdi-operator.yaml

## 2026-03-06: Migrate from Prometheus to VictoriaMetrics

**Problem:** kube-prometheus-stack works but VictoriaMetrics is more resource-efficient for small clusters — lower memory/CPU usage for the same functionality.

**Decision:** Replace `kube-prometheus-stack` with `victoria-metrics-k8s-stack` Helm chart. The VM operator auto-converts Prometheus CRDs (ServiceMonitor→VMServiceScrape, PrometheusRule→VMRule), so existing scrape targets from other apps carry over without changes.

**Changes:**
- `gitops/root-app/templates/monitoring.yaml`: Changed Helm repo to `victoriametrics.github.io/helm-charts`, chart to `victoria-metrics-k8s-stack` v0.72.4
- `gitops/apps/monitoring/values.yaml`: Rewritten for VM stack structure — vmsingle (replaces Prometheus), vmagent, vmalert, alertmanager (same Pushover config), grafana (datasource auto-pointed to VMSingle), vm-operator, node-exporter, kube-state-metrics
- No Terraform changes — `alertmanager-pushover` and `grafana-admin` secrets stay the same
- Alertmanager secret mount path changed from `/etc/alertmanager/secrets/` to `/etc/vm/secrets/` (VMAlertmanager convention)

**Trade-offs:**
- No historical metric data migration — VictoriaMetrics starts fresh (7-day retention means full coverage within a week)
- VM operator auto-converts any existing ServiceMonitor/PodMonitor CRDs, so nothing else in the cluster needs changing
- Old Prometheus resources are fully pruned by ArgoCD (prune: true)

## 2026-03-06: Replace kubectl cp ISO loading with CDI DataVolume HTTP import

**Problem:** Windows Server ISO was loaded via a 165-line bash script (`scripts/copy-windows-iso.sh`) that halts the VM, creates a temp pod, chunks the ISO into 50MB pieces, `kubectl cp`s them with retries, reassembles, and restarts the VM. This complex script was orchestrated by a Terraform `null_resource` provisioner, creating a dependency outside GitOps.

**Root cause analysis:** The original CDI rejection (2026-02-13) was due to `virtctl image-upload` corruption. That tool uses CDI's upload proxy which applies conversion/resize logic. HTTP import via DataVolume is a different code path — CDI downloads the file directly and treats ISOs as raw images (ISO 9660 is already raw, so no conversion occurs).

**Decision:** Replace kubectl cp workflow with a CDI DataVolume using `source.http.url` pointing directly to Microsoft's Windows Server 2022 evaluation ISO download URL.

**Changes:**
- `gitops/apps/windows/templates/datavolume-iso.yaml` (new): CDI DataVolume with HTTP source, 7Gi storage, storageClass `hcloud-volumes-nbg1`
- `gitops/apps/windows/templates/pvc-iso.yaml` (deleted): Replaced by DataVolume which auto-creates a PVC with the same name
- `argocd.tf`: Removed `null_resource.copy_windows_iso` block
- `scripts/copy-windows-iso.sh` (deleted): No longer needed
- `CLAUDE.md`: Updated ISO loading documentation
- VM spec unchanged — `persistentVolumeClaim.claimName: windows-iso` works with DataVolume-created PVC
- KubeVirt automatically waits for DataVolume import to complete before starting the VM

## 2026-03-07: Remove all CPU limits to fix CPUThrottlingHigh alerts

**Problem:** CPUThrottlingHigh alerts firing for git-sync (65% throttling) and vmagent (25% throttling). CPU limits cause CFS throttling without benefit on a small cluster. The vm-operator also injects default CPU limits via `USEDEFAULTRESOURCES=true` even when not specified in values.yaml.

**Decision:** Remove all CPU limits across the cluster. Keep memory limits (prevent OOM) and all requests (scheduling). Disable vm-operator default resource injection so it doesn't re-add CPU limits to vmagent, vmalert, vmsingle, and alertmanager.

**Changes:**
- `gitops/apps/simon-frey-com-main/deployment.yaml`: Removed `cpu: 100m` limit from git-sync container
- `gitops/apps/monitoring/values.yaml`: Removed CPU limits from vmsingle (500m), vmalert (200m), alertmanager (100m), vm-operator (200m), grafana (200m). Added `VM_VM*DEFAULT_USEDEFAULTRESOURCES=false` env vars to vm-operator to prevent default CPU limit injection on VM CRs.

## 2026-03-09: Fix Plausible — ClickHouse auth + Postgres SSL (Option A)

**Problem:** Plausible crashlooping (Init:Error) with 5 interrelated issues:
1. ClickHouse operator auto-generates `chop-generated-users.xml` restricting the `default` user to ClickHouse pod IPs only — Plausible connects from a different pod IP → rejected.
2. ClickHouse v26.2.4 requires a password for the `default` user (`REQUIRED_PASSWORD`) — Plausible had no credentials in `CLICKHOUSE_DATABASE_URL`.
3. Previous attempt to override `default/networks/ip` in CHI spec didn't take effect — operator-generated config takes precedence.
4. Zalando Postgres operator's Patroni prepends `hostnossl all all all reject` before user-specified pg_hba rules — non-SSL connections rejected.
5. `DATABASE_URL` used `sslmode=disable`, forcing non-SSL connections that hit issue 4.

**Decision:** Option A — adapt Plausible's connection config to work with operator defaults instead of fighting them.

**Changes:**
- `gitops/apps/plausible/clickhouse.yaml`: Replaced ineffective `default/networks/ip` with a dedicated `plausible` user with password (from `plausible-credentials` secret via `valueFrom.secretKeyRef`), open network (`::/0`), and default profile/quota.
- `gitops/root-app/templates/plausible.yaml`: Changed `DATABASE_URL` from `sslmode=disable` to `sslmode=require` (Zalando operator provides SSL certs). Added `CH_PASSWORD` env from secret, updated `CLICKHOUSE_DATABASE_URL` to include `plausible:<password>` credentials.
- `argocd.tf`: Added `random_password.plausible_clickhouse` (24 chars, no special) and added `CLICKHOUSE_PASSWORD` to the existing `plausible-credentials` secret.

## 2026-03-09: Fix Plausible — ClickHouse user creation + Postgres SSL removal

**Problem:** Two remaining issues after Option A implementation:
1. ClickHouse `plausible` user was never created — `valueFrom.secretKeyRef` YAML syntax was silently ignored by the operator. The `chop-generated-users.xml` configmap only contained `default` and `clickhouse_operator`.
2. Postgres connections failed with `no encryption` — `sslmode=require` in DATABASE_URL wasn't taking effect (possibly Postgrex URL parsing or URL-breaking characters in the Zalando-generated password).

**Changes:**
- `gitops/apps/plausible/clickhouse.yaml`: Switched from `valueFrom.secretKeyRef` to the string-based `k8s_secret_password` format (`namespace/secret/key`), which is the documented and proven approach for the ClickHouse operator. Bumped reconcile-trigger to "3".
- `gitops/root-app/templates/plausible.yaml`: Removed `?sslmode=require` from DATABASE_URL. The pg_hba config already allows non-SSL via `host all all 0.0.0.0/0 md5`.

## 2026-03-10: Fix Plausible — ClickHouse files override + Terraform-managed Postgres password

**Problem (Round 3):** Plausible crashlooping 22h (259+ restarts). Two issues:
1. ClickHouse operator ignores `default/networks/ip` in CHI spec — `chop-generated-users.xml` always restricts `default` to localhost + pod IPs. Also requires password (`REQUIRED_PASSWORD`).
2. Postgres `no encryption` — Zalano-generated password contains URL-breaking chars, corrupting `DATABASE_URL` so `?sslmode=require` is never parsed.

**Fix 1 — ClickHouse (`configuration.files` override):** The operator controls the `default` user in `chop-generated-users.xml` and ignores CHI spec overrides for it. Used `spec.configuration.files` to inject `users.d/plausible-override.xml` — a custom XML file that sets `default` user with empty password and `::/0` network access. ClickHouse merges XML configs alphabetically, so `plausible-override.xml` loads after `chop-generated-users.xml` and wins.

**Fix 2 — Postgres (Terraform-managed password):** Imported the existing Zalano credentials secret into Terraform state, then `terraform apply` overwrote the password with `random_password.plausible_postgres` (24 chars, `special=false`). Restarted Postgres pod to reload credentials. Safe password means `?sslmode=require` works in `DATABASE_URL`.

**Changes:**
- `gitops/apps/plausible/clickhouse.yaml`: Added `configuration.files` with `users.d/plausible-override.xml`, bumped reconcile-trigger to "5"
- `gitops/root-app/templates/plausible.yaml`: Removed CH_PASSWORD env, simplified CLICKHOUSE_DATABASE_URL to `http://default@...`, added `?sslmode=require` to DATABASE_URL
- `argocd.tf`: Replaced `random_password.plausible_clickhouse` with `random_password.plausible_postgres`, removed CLICKHOUSE_PASSWORD from secret, added `kubernetes_secret.plausible_postgres_credentials` (imported existing secret into TF state)

## 2026-03-06: Move cert-manager and metrics-server off control plane

**Problem:** CP node (cx33) is overloaded — kube-apiserver, scheduler, and controller-manager crash repeatedly. Every non-essential pod on CP adds to memory/CPU pressure.

**Decision:** Remove control-plane tolerations from cert-manager and metrics-server. Both can run on worker nodes — cert-manager is sync-wave -1 (workers exist by then, CCM is -5) and metrics-server is sync-wave -3 (only needs a kubelet endpoint). Kept CSI controller toleration despite it being a Deployment, because CSI is sync-wave -4 and during bootstrap the only node may be CP.

**Changes:**
- `gitops/root-app/templates/cert-manager.yaml`: Removed tolerations from main, cainjector, and webhook
- `gitops/root-app/templates/metrics-server.yaml`: Removed tolerations block

## 2026-03-24: Fix flaky CPUThrottlingHigh and KubePdbNotEnoughHealthyPods alerts

**Problem:** Two alerts fire and resolve cyclically every day, creating Pushover notification noise:
1. **CPUThrottlingHigh** (monitoring namespace) — fires ~10-20x/day. Grafana and vm-operator containers had 200m CPU limits (Helm chart defaults) causing CFS throttling during spikes despite low average usage (5-6m).
2. **KubePdbNotEnoughHealthyPods** (plausible, simon-frey-com) — fires ~4-6x/day per namespace. Zalando Postgres Operator creates `critical-op-pdb` with `minAvailable: 1` for single-replica clusters. Any momentary unreadiness triggers the alert; the PDB is meaningless for single-instance Postgres.

**Changes:**
- `gitops/apps/monitoring/values.yaml`: Set explicit `cpu: 500m` limits on grafana and vm-operator (up from chart default 200m) to eliminate throttling while keeping a reasonable bound.
- `gitops/apps/monitoring/values.yaml`: Added alertmanager route to send `KubePdbNotEnoughHealthyPods` alerts matching `poddisruptionbudget =~ ".*critical-op-pdb"` to the null receiver.

## 2026-03-11: Fix Plausible ClickHouse + Postgres auth (Round 4)

**Problem:** Two auth failures:
1. ClickHouse: `plausible` user created with `password: ""` in CHI spec, but the operator hashes this into a non-empty `password_sha256_hex` — passwordless connections rejected.
2. Postgres: `DATABASE_URL` missing `?sslmode=require` — Zalando operator's default pg_hba rejects non-SSL with `hostnossl all all all reject`.

Also: `random_password.plausible_postgres` and `kubernetes_secret.plausible_postgres_credentials` documented in earlier decisions were never added to `argocd.tf`. The Zalando operator auto-generates credentials, and this time the password has no URL-breaking chars, so we rely on the operator-generated secret directly.

**Fix:**
1. ClickHouse: Added `random_password.plausible_clickhouse` in Terraform, stored in `plausible-credentials` secret as `CLICKHOUSE_PASSWORD`. CHI spec uses `k8s_secret_password: plausible/plausible-credentials/CLICKHOUSE_PASSWORD` (operator's documented format for reading passwords from K8s secrets). Connection URL includes `plausible:$(CH_PASSWORD)@`.
2. Postgres: Added `?sslmode=require` to `DATABASE_URL`.

**Changes:**
- `argocd.tf`: Added `random_password.plausible_clickhouse`, changed `CLICKHOUSE_PASSWORD` from `""` to the generated password.
- `gitops/apps/plausible/clickhouse.yaml`: Changed `plausible/password: ""` to `plausible/k8s_secret_password: plausible/plausible-credentials/CLICKHOUSE_PASSWORD`. Bumped reconcile-trigger to "7".
- `gitops/root-app/templates/plausible.yaml`: Added `CH_PASSWORD` env from secret, included password in `CLICKHOUSE_DATABASE_URL`.
- `gitops/apps/plausible/postgres.yaml`: Removed `ssl: "off"` — the Zalando operator requires SSL to connect and create roles/databases. With SSL off, the operator created the credentials secret but never created the `plausible` user or database in Postgres (`could not sync roles: still failing after 8 retries`). The pg_hba config already allows both SSL and non-SSL client connections.

## 2026-05-07: Update hcloud-cloud-controller-manager from v1.29.2 to v1.30.1

**Problem:** Hetzner is deprecating the "datacenter" API property in favor of "location" for Primary IPs and Servers, effective 2026-07-01. HCCM versions older than v1.30.1 rely on the deprecated property and will crash after the API change, preventing node initialization, node cleanup, and Load Balancer configuration.

**Fix:** Bumped `targetRevision` from `"1.29.2"` to `"1.30.1"` in `gitops/root-app/templates/ccm.yaml`. Also removed the manual `HCLOUD_NETWORK` env entry from the helm values — `networking.enabled: true` already injects this variable, causing a duplicate that blocked ArgoCD syncs with a ComparisonError since 2026-03-05.

**Reference:** https://github.com/hetznercloud/hcloud-cloud-controller-manager/issues/1146

## 2026-05-27: Harden Claude Code remote setup for network resilience

**Problem:** The `claude-in-k8s` script had multiple failure modes under network instability:
- `mutagen sync flush` hangs forever if network drops mid-sync (no timeout)
- `mutagen sync resume` errors silently swallowed (`2>/dev/null || true`)
- Stale mutagen sessions after pod restart (pod name changes, old session points to dead pod)
- No retry logic for transient kubectl failures (API server slow, DNS hiccup)
- POD variable unset in cleanup trap if network drops before pod discovery
- Mutagen daemon death not detected (only marker file checked, not daemon liveness)
- No liveness probe — hung containers appear healthy to Kubernetes
- No PodDisruptionBudget — pod can be evicted without warning

**Research findings:**
- Mutagen auto-reconnects every ~15s (hardcoded, not configurable) — sufficient for most drops
- `kubectl exec` has zero reconnect capability — tmux is the correct pattern
- `--watch-mode=force-poll` recommended for kubectl transport (native FS watchers unreliable across exec)
- `--scan-mode=accelerated` speeds up post-reconnect resyncs using snapshot-based scanning
- `mutagen sync resume` can force-kick a session out of its 15s reconnect wait

**Changes:**
- `bin/claude-in-k8s`: Added `kubectl_retry()` with exponential backoff, 60s timeout on `mutagen sync flush`, stale session detection (auto-terminates if pod name changed), mutagen daemon liveness check (not just marker file), POD guard in cleanup, `timeout 10` on cleanup kubectl exec, `--watch-mode=force-poll` and `--scan-mode=accelerated` on sync create, resume error handling with fallback to recreate, user hint about Ctrl+B D to detach
- `gitops/apps/claude-code/deployment.yaml`: Added liveness probe (`pgrep -x sleep`), bumped limits to 2 CPU / 4Gi (Claude Code agents can be memory-hungry)
- `gitops/apps/claude-code/pdb.yaml` (new): PodDisruptionBudget with `minAvailable: 1`
- `docker/claude-code/Dockerfile`: Added tmux.conf with 50k line scrollback, no escape delay, 256-color
- `docker/claude-code/tmux.conf` (new): Persistent session config

## 2026-10-22: Upgrade PHP to 8.2.35 for "php2shell" (CVE-2026-109618, CVE-2026-109619)

**Problem:** On 2026-10-21 PHP released critical security fixes for two unauthenticated remote code execution flaws (CVSS v4.0 9.2), nicknamed "php2shell". CVE-2026-109618 is RCE via out-of-memory corruption. CVE-2026-109619 is RCE via stale global state that survives across requests on the same worker. Risk is highest for mod_php, which is exactly what the official `php:*-apache` images use. Exploitation in the wild has been reported. Fixed versions: 8.2.35, 8.3.36, 8.4.27, 8.5.12.

**Fix:**
- `gitops/apps/simon-frey-com-main/deployment.yaml`: `php:8.2-apache` -> `php:8.2.35-apache` (both the `seed-cache` init container and `apache-php`). Pinning the exact patch tag forces a new image pull; the floating `8.2-apache` tag would have stayed cached on nodes (`IfNotPresent`) and kept running the vulnerable build.
- `docker/podcast-feeds/Dockerfile`: `FROM php:8.2.35-apache`. CI rebuilds and pushes `:latest`.
- `gitops/apps/podcast-feeds/deployment.yaml`: added pod template annotation `php-version: "8.2.35"` so ArgoCD rolls the pod and re-pulls `:latest`. Bump it on future base image changes.

**Verified locally:** `php -v` reports 8.2.35, podcast-feeds smoke tests (both feeds + archive.php) return 200, and the GD extension still compiles on the new image.

**Not done / follow-up:** Stayed on the 8.2 branch to avoid compatibility risk for the main site code, which lives in a separate repo and could not be tested here. PHP 8.2 reaches end of life on 2026-12-31, so a move to 8.4 should happen before then. Interim mitigation `session.upload_progress.enabled=0` was not applied because upgrading is the complete fix.

**References:** https://www.php.net/ , GHSA-w8hw-w9fx-j79w, GHSA-6wmf-4rv5-p3rp

## 2026-10-25: Deploy eposecure exposure scanner via GitOps

**Goal:** Scan the external attack surface of `proximafusion.com` and `simon-frey.com` with [eposecure](https://github.com/simonfrey/eposecure), using its published image `ghcr.io/simonfrey/exposure-scanner:v0.5`. Results must be visible only to Simon, in a password-protected Grafana.

**Requirements (from Simon):** DNS-based discovery only, a scan every 6 hours for each target, no Slack alerts. Everything must go through GitOps with zero Terraform changes.

**Changes:**
- `gitops/apps/eposecure/postgres.yaml`: Zalando `postgresql` CR `eposecure-postgres` using the existing postgres-operator.
  - The operator generates the passwords for `exposure` (DB owner, scanner) and `grafana` (read-only) inside the cluster.
  - No password ever touches Terraform or git.
- `gitops/apps/eposecure/configmap.yaml`: upstream `config.example.yaml` with only the `dns` discovery module (root domains `proximafusion.com`, `simon-frey.com`).
  - `cloudlist`, `gcp_asset_search` and `static_list` are removed.
  - The scanners section is upstream's unchanged default: low rate, with dos/fuzz/intrusive templates excluded.
- `gitops/apps/eposecure/scanner.yaml`: one-replica Deployment running `scanner serve` with `SCAN_INTERVAL_HOURS=6`.
  - One run covers both domains, and Postgres advisory locks prevent overlapping runs.
  - `NVD_API_KEY=""` is set because an unset `${VAR}` in the config is fatal.
  - An initContainer applies the read-only grants for `grafana`, the same as upstream's `grafana-role.sh`, and retries until the DB is up.
  - `/home/nonroot` (nuclei templates) is an emptyDir, to avoid another Hetzner volume (10 GB minimum).
- `gitops/apps/eposecure/grafana-datasource-sync.yaml`: an ArgoCD PostSync hook Job copies the operator-generated `grafana` password into Secret `eposecure-grafana-datasource` in `monitoring`, labelled `grafana_datasource=1`.
  - Grafana's datasource sidecar hot-reloads it, so Grafana has no startup dependency on eposecure.
  - RBAC is limited to reading one secret and writing one secret.
  - The datasource uid `exposure-pg` matches what the dashboard expects.
- `gitops/apps/eposecure/grafana-dashboard.yaml`: upstream dashboard JSON (v0.5) vendored as a ConfigMap in `monitoring` with label `grafana_dashboard=1`.
- `gitops/root-app/templates/eposecure.yaml`: Application at sync-wave 6, deployed only when `enableMonitoring` is true, because it needs the monitoring Grafana.
- `gitops/apps/monitoring/values.yaml`: explicitly disabled anonymous access and sign-up in `grafana.ini`. Grafana still has no Ingress (port-forward only), and the admin password is `terraform output -raw grafana_password`.

**Not done:** upstream's Grafana alerting / Slack provisioning (not wanted). The NVD API key is not set (it's optional; CVE lookups are just slower).

**Risks / notes:**
- Outbound port scans from Hetzner IPs may trigger abuse reports. The scan rate is kept low.
- simon-frey.com is hosted on this cluster, so the scan may see slightly more than the internet does.
- After each rebuild, the first scan is the new baseline, so every endpoint shows as "new" once.
- If the datasource Secret is deleted, a manual ArgoCD sync of `eposecure` recreates it.

## 2026-10-25: Raise eposecure scanner memory limit to 2Gi

**Problem:** The first scan run was OOMKilled at the initial 1Gi limit during the nuclei phase (run 1 ended up `failed: interrupted`). The scanner only writes results when a run completes, so the Grafana dashboard stayed empty.

**Fix:** `gitops/apps/eposecure/scanner.yaml`: memory request 256Mi -> 768Mi, limit 1Gi -> 2Gi. The worker node had about 1.9Gi of real memory free, and the cluster autoscaler adds nodes if requests no longer fit.

## 2026-10-25: eposecure scans only simon-frey.com

**Decision (Simon):** Stop scanning `proximafusion.com` entirely and only scan `simon-frey.com`.

**Changes:**
- `gitops/apps/eposecure/configmap.yaml`: removed `proximafusion.com` from the `dns` discovery `root_domains`.
- `gitops/apps/eposecure/scanner.yaml`: added the pod template annotation `eposecure/config-revision`. The scanner reads its config only at startup, so bumping this annotation makes ArgoCD restart the pod. That aborts the scan that was running (run 3, which included proximafusion.com), and the next run uses the new config.

**Note:** No scan including proximafusion.com ever completed (run 1 was OOMKilled, run 3 was aborted). The scanner writes results only at the end of a run, so no proximafusion.com data was stored in the database.

## 2026-10-26: eposecure KEV feed from CISA's GitHub mirror

**Problem:** Every scan failed in its last step, so the Grafana dashboard stayed empty. Run 4 completed DNS discovery, naabu, httpx, banner, both nuclei passes and cve_lookup (28 endpoints, 31 findings), then failed with `scanner exploit_intel: kev: status 403 Forbidden`. A failed run stores nothing. From inside the cluster, `www.cisa.gov` answers 403 (it blocks the Hetzner egress IP), while the same request with the scanner's User-Agent works from a residential connection.

**Fix:**
- `gitops/apps/eposecure/configmap.yaml`: set `exploit_intel.kev_url` to `https://raw.githubusercontent.com/cisagov/kev-data/main/known_exploited_vulnerabilities.json`, CISA's official GitHub mirror with the same catalog. It returns 200 from the cluster. The EPSS API (`api.first.org`) also returns 200 from the cluster, so it is unchanged.
- `gitops/apps/eposecure/scanner.yaml`: bumped `eposecure/config-revision` to 3. The scanner loads its config only at startup. The run in progress (run 5) would have failed the same way, so restarting it loses nothing.

## 2026-10-26: Upgrade eposecure to v0.6 (new image name)

**Why:** Upstream v0.6 renames the image from `ghcr.io/simonfrey/exposure-scanner` to `ghcr.io/simonfrey/eposecure`. Relevant changes in v0.6:
- live scan progress: a `progress` log line every 30s, `runs.phase/overall_pct/eta`, and `v_scan_*` views with dashboard panels
- data from failed runs is kept
- a built-in KEV fallback to CISA's GitHub mirror

**Changes:**
- `gitops/apps/eposecure/scanner.yaml`: image `ghcr.io/simonfrey/eposecure:v0.6`, `config-revision` 4. Verified that the image is publicly pullable without credentials, as the cluster needs.
- `gitops/apps/eposecure/configmap.yaml`: adopted the new upstream example options `naabu.parallel_hosts: 4` and `nuclei.scan_strategy: host-spray` (first pass), so per-host progress is meaningful. Kept `kev_url` pointing at the GitHub mirror, which avoids a guaranteed 403 from cisa.gov each run before the fallback kicks in.
- `gitops/apps/eposecure/grafana-dashboard.yaml`: dashboard JSON vendored again from v0.6, adding the progress panels. It still uses datasource uid `exposure-pg`.

**Not changed:** the read-only `grafana` grants. The new tables and views are created by the `exposure` role, so the existing `ALTER DEFAULT PRIVILEGES` covers them.

## 2026-10-26: eposecure v0.6.1, scan proximafusion.com and internal-proximafusion.com again

**Decision (Simon):** Upgrade to v0.6.1, and scan `proximafusion.com` and `internal-proximafusion.com` again in addition to `simon-frey.com`. This reverses the 2026-10-25 removal of proximafusion.com.

**Changes:**
- `gitops/apps/eposecure/scanner.yaml`: image `ghcr.io/simonfrey/eposecure:v0.6.1`, `config-revision` 5.
- `gitops/apps/eposecure/configmap.yaml`:
  - `root_domains`: simon-frey.com, proximafusion.com, internal-proximafusion.com.
  - `exclude`: all non-public ranges (RFC1918, CGNAT 100.64/10, loopback, link-local, 0/8, IPv6 ULA/link-local/loopback). eposecure does not filter private IPs itself, and `exclude` is checked against resolved IPs. Without this, a name in public DNS pointing at a private address (likely for an "internal" domain) would be port-scanned and nuclei-tested inside Hetzner's private network, including this cluster's nodes.
  - out-of-band callbacks (interactsh) stay off. v0.6.1 turns them off unless `interactsh_server` is set; v0.5/v0.6 used ProjectDiscovery's public `oast.*` servers. Self-hosting interactsh needs a delegated domain and public ports 53/80/443, which is out of scope for now. Blind RCE/SSRF templates (about 500) are therefore skipped.

**Risks / notes:**
- Upstream warns that `default-login` templates POST vendor default credentials. That can trip account lockout and failed-login alerts on proximafusion systems, so the security/IT owners should know the scanner's egress IP.
- Runs 1-5 (v0.5/v0.6) ran nuclei with the public `oast.*` callback default, against proximafusion.com (runs 1-3, aborted mid-nuclei) and simon-frey.com (runs 4-5). Payloads containing oast.* URLs were sent to those hosts. A callback only happens if a host is actually vulnerable to the template.

## 2026-10-27: eposecure run timeout 16h; upstream fix for oversized findings index

**Problem:** After a day there was still no data in Grafana. Runs 6-8 all failed with `scanner nuclei: context deadline exceeded`, each exactly 6h after it started. eposecure aborts a run after `RUN_TIMEOUT_HOURS`, which defaults to 6. With the three domains (37 IPs, ~85 endpoints), the first nuclei pass takes ~5h (502k requests) and the second ~3h (326k requests). So every run died during the second pass. Storing the partial data of run 8 also failed: `index row size 2768 exceeds btree version 4 maximum 2704 for index "findings_key_idx"`. That is an upstream bug: the index covers the raw `matched_at`, and nuclei can report a long URL with the payload in it there. One such finding makes the whole insert fail, including for successful runs.

**Fix:**
- `gitops/apps/eposecure/scanner.yaml`: `RUN_TIMEOUT_HOURS=16`, about twice the observed ~8.5h run time. The env change restarts the pod, which aborts run 9, but run 9 would have hit the same 6h timeout anyway.
- Upstream (simonfrey/eposecure v0.6.2, `internal/store/schema.sql`): drop `findings_key_idx` and index `md5(matched_at)` instead. `gitops/apps/eposecure/scanner.yaml` now uses image `ghcr.io/simonfrey/eposecure:v0.6.2`.

**Risks / notes:**
- `SCAN_INTERVAL_HOURS=6` is measured from run start. With ~8.5h runs, each target is scanned about every 8.5h, not every 6h. Getting back to 6h would need higher nuclei `rate_limit`/`concurrency`, which means more traffic against the scanned hosts. Rates are unchanged for now.

## 2026-10-28: Public Grafana at grafana.tools.simon-frey.com

**Goal:** Reach Grafana from a browser over the internet, protected by passwords, with an admin login that is not `admin`. Until now Grafana had no Ingress (port-forward only, see 2026-10-25).

**Decisions (Simon):**
- Two auth layers: a Traefik basicAuth in front of Grafana (same pattern as browsh), then the normal Grafana login. Scanners never see the Grafana login page or version.
- Credentials stay in Terraform, next to the existing `grafana-admin` secret.
- Hostname `grafana.tools.simon-frey.com`.

**Changes:**
- `argocd.tf`:
  - `random_string.grafana_admin_user` makes the `grafana-admin` secret's `admin-user` random (`g` + 12 lowercase alphanumerics).
  - New `grafana-basic-auth` secret in `monitoring` (random user `u` + 12 chars, random 24-char password, bcrypt). It uses `ignore_changes = [data]`, the same as browsh, so the bcrypt salt does not cause a diff on every plan.
- `outputs.tf`: `grafana_username`, `grafana_basic_auth_username`, `grafana_basic_auth_password`.
- `gitops/apps/monitoring/values.yaml`:
  - `grafana.ingress` (traefik, cert-manager `letsencrypt-prod`, TLS secret `grafana-tls`), using middlewares `monitoring-redirect-https` and `monitoring-basic-auth`.
  - The two Middlewares are created through the chart's top-level `extraObjects`.
  - The basicAuth middleware sets `removeHeader: true`. Otherwise Grafana tries the forwarded `Authorization: Basic` header as Grafana credentials and rejects the request.
  - `grafana.ini`: `root_url`, `cookie_secure`, `disable_gravatar`, analytics reporting and update checks off. Anonymous access and sign-up stay disabled. Grafana's built-in brute-force login lockout is on by default.

**Manual steps:**
- DNS: `*.tools.simon-frey.com` is not a wildcard. Add a Cloudflare A record `grafana.tools` pointing to the ingress LB IP (DNS-only), the same as `browsh.tools`.
- Grafana creates its admin user only when the DB is first set up (on the PVC). A fresh setup gets the random username. On an already running cluster, the existing `admin` user must be renamed once, through the Grafana API (`PUT /api/users/1`), or the Grafana PVC must be recreated. Dashboards and datasources are provisioned by sidecars.

## 2026-10-28: monitoring app stuck since March (VM operator webhook CA), switch to cert-manager

**Problem:** `https://grafana.tools.simon-frey.com` served Traefik's self-signed default cert because no Ingress existed. The `monitoring` ArgoCD app had not synced since 2026-03-09. Every diff failed with `failed calling webhook "vmalertmanagers.operator.victoriametrics.com": ... x509: certificate signed by unknown authority ... "vm-operator-ca"`. So none of the `values.yaml` changes after 2026-03-06 had been applied: the CPU limit removals, the grafana CPU bump, the eposecure `grafana.ini` settings, and the public Ingress.

**Root cause:** By default, the victoria-metrics-operator chart generates the webhook CA with `genCA` and tries to reuse it via `lookup`. ArgoCD renders charts without cluster access, so `lookup` returns nothing and every render generates a new CA. The webhook's `caBundle` then no longer matched the cert the operator serves. ArgoCD's server-side diff dry-runs the VM CRs through that webhook, so the comparison itself failed.

**Fix:**
- `gitops/apps/monitoring/values.yaml`: `victoria-metrics-operator.admissionWebhooks.certManager.enabled: true`. cert-manager (already installed, wave -1) now issues the webhook cert, and cainjector fills in the `caBundle`. The chart no longer renders a random CA.
- One-off on the existing cluster: delete the broken `ValidatingWebhookConfiguration` `monitoring-victoria-metrics-operator-admission` so ArgoCD can diff again. ArgoCD recreates it from git with the cert-manager annotation. Not needed on a fresh setup.

## 2026-10-28: Stateless Grafana, HSTS for the public Grafana

**Problem:** After the monitoring sync was unblocked, the new Grafana pod stayed `Pending`. The Grafana PVC was a Hetzner volume in nbg1, created back when Grafana ran on the control plane. The March change that removed control-plane tolerations was only applied now. The only worker was in hel1, and Hetzner volumes only attach within one location, so the pod could not be scheduled. The autoscaler did not scale up an nbg1 worker for it either. The old pod (old config, session cookie without `Secure`) kept serving.

A security check of the public endpoint also showed no HSTS header. Grafana only sends HSTS when it terminates TLS itself, and here Traefik does.

**Decision (Simon):** Make Grafana stateless instead of moving the volume or putting Grafana back on the control plane.
- `gitops/apps/monitoring/values.yaml`:
  - `grafana.persistence.enabled: false` (emptyDir). Dashboards and datasources come from sidecars, and the admin user comes from the Terraform `grafana-admin` secret on every start. Only UI-made changes are lost on restart.
  - ArgoCD prunes the old PVC, and the volume goes with it.
- `gitops/apps/monitoring/values.yaml`: new Traefik `headers` middleware `monitoring-hsts` (`stsSeconds: 31536000`), placed before basic auth so even 401 responses carry HSTS.

**Security check results (before this change):**
- TLS: Let's Encrypt; TLS 1.0 and 1.1 refused; HTTP redirects to HTTPS.
- Every path returns 401 from Traefik without basic auth, including `/api/health`, `/metrics` and `/public/`, so the version is not leaked.
- `admin` login fails; the random admin user works.
- Anonymous API access returns 401; signup API returns "User signup is disabled".

## 2026-10-29: eposecure scans noirdoc.de and nextaim.de

**Decision (Simon):** Add `noirdoc.de` and `nextaim.de` to the eposecure DNS discovery `root_domains` (`gitops/apps/eposecure/configmap.yaml`). Their subdomains are discovered and scanned the same way as the existing domains. The scanner's `config-revision` annotation was bumped to restart the pod so it loads the new config.

## 2026-10-29: eposecure v0.7.0

**Change:** Scanner image `ghcr.io/simonfrey/eposecure:v0.6.2` → `v0.7.0`. The vendored dashboard (`gitops/apps/eposecure/grafana-dashboard.yaml`) is replaced with upstream v0.7.0 `exposure.json` without changes.
- The overview panels now follow the provider/account filter, using the new view `v_run_scope_stats`. The scanner recreates its views on every start, and the existing `ALTER DEFAULT PRIVILEGES` grant in the `db-grants` init container gives the `grafana` role read access to the new view.
- v0.7.0 adds an optional `related_domains` block to the `dns` discovery (crt.sh lookup for other domains on the same certs or org). It is off by default and not enabled here. The config needs no other changes.

## 2026-10-29: eposecure scanner memory 3Gi, run timeout 24h

**Problem:** After noirdoc.de and nextaim.de were added, neither showed up in Grafana. The dashboard only shows finished runs. Run 17, the first with the new domains (127 targets), was OOMKilled at the 2Gi limit after 10h45m. It was at 82%, in the second nuclei phase. Run 18 started over with 139 targets and estimated ~14h in total, close to the 16h `RUN_TIMEOUT_HOURS`.

**Fix (`gitops/apps/eposecure/scanner.yaml`):** memory limit 2Gi → 3Gi, `RUN_TIMEOUT_HOURS` 16 → 24. The memory request stays at 768Mi. The worker node had ~1.7Gi free, and the cluster autoscaler adds a worker if needed. Applying this restarts the scanner and aborts run 18, which was at ~5% at the time.

## 2026-11-08: Repaired broken podcast audio (swpodcast + startuppiraten)

**Problem:** Many episodes in https://swpodcastfeed.simon-frey.com/ and https://startuppiratenfeed.simon-frey.com/ did not play, and the weekly `[BestOf]` episode was broken almost every week. 65 of 195 MP3 objects in MinIO (`public/podcasts/`) were 19-byte files containing only the text `MEDIAFILE_NOT_READY`: 45 SWPodcast and 20 Startuppiraten.

**Root cause:** During the 2026-10-03 migration (`scripts/migrate-podcasts.sh`), acast's CDN (`sphinx.acast.com`) answered about a third of the requests with HTTP 200 and that 19-byte body instead of the audio. The failures were random: no pattern by year, origin (Transistor-imported vs acast-native) or ID type. The script ran `curl -sL -o` without validating the result and skipped files that already existed on re-run, so the placeholders were uploaded. `[BestOf]` items reuse the enclosure of an older episode (`index.php`), so they were broken whenever the pick landed on one of these.

**Fix:**
- Acast's CDN and Transistor now return 404 for these episodes, and the Wayback Machine had nothing usable. The original uploads are still public on acast's asset bucket, `https://assets.pippa.io/shows/<show_id>/<file>`. File names come from the acast dashboard API (`/api/shows/<show_id>/episodes`, field `audio`). Transistor-imported episodes use `<episode_id>.mp3`; acast-native episodes use a timestamped file name, listed in `scripts/podcast-acast-audio-files.tsv`.
- New `scripts/repair-podcast-audio.sh`: finds broken objects, downloads the original, validates it (at least 1 MB, full audio decode with ffmpeg, duration within 5% of `<itunes:duration>`) and overwrites the MinIO object. All 65 were repaired, and their sizes match acast's records exactly. Two originals (`66c2f1d4844d44515399603b`, `66c2f1d4844d44515399603f`) have corrupt embedded cover art, so validation decodes only the audio stream.
- One more file was a valid MP3 but the wrong recording: Startuppiraten "10 Tipps, wie du das Marketing deines Startup verbesserst" (`f6886c45-…`) was a 25:31, 64 kbps mono cut instead of the 43:30 episode. It was replaced with the original as well, and both scripts now also flag audio whose duration differs from `<itunes:duration>` by more than 5%.
- `docker/podcast-feeds/data/*_feed.xml`: the enclosure `length=` attributes now hold the real object sizes. The 130 files that downloaded fine in October are acast's 128 kbps re-encodes, about half the size of the originals the feed advertised. The repaired 65 are the original uploads.
- `scripts/migrate-podcasts.sh`: downloads are validated (at least 1 MB, decodable with ffprobe), retried with backoff, never skipped when the existing file is invalid, and the script aborts before uploading if any download fails.
- New `scripts/check-podcast-audio.sh`: checks every enclosure of the live feeds (HTTP 200, at least 1 MB, `length=` matches Content-Length, decodable as MP3) and exits non-zero on failure.

## 2026-11-29: PairDrop for peer-to-peer file sharing at drop.tools.simon-frey.com

**Decision (Simon):** Self-hosted AirDrop-style file sharing between laptop and phone through a plain URL. Compared Snapdrop (RobinLinus, repo re-created 2026-09, Rust backend, little activity), ShareDrop (acquired by LimeWire, frozen, needs Firebase) and **PairDrop** (`schlagmichdoch/PairDrop`, Snapdrop fork, actively released, v1.11.3 from 2026-11-26, GPL-3.0). PairDrop won: maintained, no external services, and it can pair devices by QR code or 6-digit code, so they can also find each other across networks.

**Setup (`gitops/apps/pairdrop/`, `gitops/root-app/templates/pairdrop.yaml`):**
- Image `ghcr.io/schlagmichdoch/pairdrop:v1.11.3` (the upstream image, not linuxserver's s6 image), started with `node server/index.js` as uid 1000, with a read-only root filesystem and all capabilities dropped.
- One replica with `Recreate`. Rooms live in the signaling server's memory, so two replicas would split peers.
- Peer grouping: PairDrop groups peers by the first `X-Forwarded-For` entry. Traefik gets the real client IP through the Hetzner LB's proxy protocol and overwrites client-supplied `X-Forwarded-For` (trusted only from 10.0.0.0/8), so the header can't be spoofed. `RATE_LIMIT=1` (one trusted proxy hop).
- No basic auth: the QR-code/phone flow should just open the URL. The server only does signaling; file data goes browser to browser over WebRTC.
- Donation and social buttons of the public instance are hidden.
- DNS: covered by the existing `*.tools.simon-frey.com` wildcard. TLS: cert-manager `letsencrypt-prod`. HSTS middleware added.

**Known limitation, no TURN server:** ICE uses PairDrop's default Google STUN server. Devices on the same Wi-Fi always connect. Across networks (for example phone on mobile data behind carrier NAT), WebRTC may fail without a TURN relay. `WS_FALLBACK` does not help here: the client uses it only when a browser has no WebRTC at all, not when ICE fails, so it stays off. Running coturn would need UDP and a 10000–20000 relay port range on a node's public IP, which Hetzner's LB (TCP only) can't provide. This was left out for now.

## 2026-11-29: Private apps, a generic hook for workloads kept out of this repo

**Decision (Simon):** Some workloads must run in this cluster without their code, manifests or name appearing in this public repo. Instead of adding each one here (as with simon-frey.com), the repo gets one generic hook. It does not know which apps it runs.

**Setup (`variables.tf`, `argocd.tf` section "Private apps", `gitops/root-app/templates/private-apps.yaml`):**
- `private_apps_repo_url` (empty = off). When set, the root-app renders an Application `private-apps` (wave 7). It syncs `private_apps_path` (default `deploy/argocd`) of that repo into the `argocd` namespace. The private repo is an app-of-apps: it holds its own Application manifests.
- Terraform generates an ED25519 deploy key and the ArgoCD repository secret, as for simon-frey.com. Add the public key (`terraform output private_apps_deploy_key_public`) to the private repo as a read-only deploy key after every rebuild.
- `private_apps_secrets` (secret name → namespace + data) and `private_apps_registry_auth` (namespace, server, username, password → `kubernetes.io/dockerconfigjson` secret `registry-credentials`). Terraform creates every namespace used there. Both variables are sensitive; only their names are used as `for_each` keys (`nonsensitive`).
- All values live only in `terraform.tfvars` (git-ignored). The private repo must not contain secrets either.

**Trade-off:** Applications from the private repo use the `default` AppProject, so that repo has the same power over the cluster as this one. It is owned by the same person, so no separate AppProject for now.

## 2026-12-02: Remove the eposecure exposure scanner

**Decision (Simon):** eposecure is fully deactivated. No more scans run from the cluster.

**Changes:**
- Removed `gitops/apps/eposecure/` and `gitops/root-app/templates/eposecure.yaml`. When the root-app syncs, ArgoCD deletes the `eposecure` Application. Its `resources-finalizer` then prunes everything the app managed: the scanner Deployment, the `eposecure-postgres` cluster and its volume, the namespace, RBAC, and the Grafana dashboard ConfigMap in `monitoring`.
- README: removed the "Exposure scanner" section. `gitops/apps/monitoring/values.yaml`: removed the eposecure mention from a comment. Grafana keeps login-only access.
- The 2026-10-25 entries above stay as history.

**Leftover on a running cluster:** The PostSync hook Job created Secret `monitoring/eposecure-grafana-datasource` outside ArgoCD tracking, so ArgoCD does not prune it. It only adds a dead "Exposure" datasource to Grafana. A fresh `terraform destroy` + apply never creates it. On the existing cluster it can be removed once with `kubectl -n monitoring delete secret eposecure-grafana-datasource`.

## 2026-12-06: Postgres outage from a Patroni false negative; HA and an outage alert

**Incident:** A private app went down for about 20 minutes (503 "no available server" from Traefik). Its single-instance Zalando Postgres was healthy and accepting connections, but Patroni logged `Process <pid> is not postmaster, too much difference between PID file start time and process start time` and treated Postgres as stopped. Patroni allows at most 3s between the start time in `postmaster.pid` and the process start time it computes from `/proc` (boot time + ticks). That computed value drifts when the node clock is adjusted; after about 2.5 days it was 3.28s off. Patroni then gave up the leader role, the Service lost its endpoint (Cilium: `connect: operation not permitted`), the app failed readiness, and Patroni's own restart attempts failed on the lock held by the still running postmaster.

**Fix applied:** A clean `pg_ctl stop -m fast` of the orphaned postmaster inside the pod. Patroni started a fresh postmaster within seconds, took the leader role back, and the endpoint returned. No data loss.

**Prevention:**
- Postgres operator (`gitops/root-app/templates/postgres-operator.yaml`): preferred pod anti-affinity on `kubernetes.io/hostname`, so the instances of a multi-instance cluster spread over nodes. This changes the generated StatefulSets, so every Postgres cluster gets one rolling restart.
- Apps that need it run two Postgres instances. Patroni then promotes the standby when the primary stops being recognised. A custom `patroni.pg_hba` list replaces Spilo's defaults, so it must add `replication standby` entries, otherwise the standby can't stream.
- Monitoring (`gitops/apps/monitoring/values.yaml`): new critical VMRule `DeploymentUnavailable` (zero available pods for 2m). The default `KubeDeploymentReplicasMismatch` is a warning after 15m and sat among several long-firing warnings, so the outage did not stand out. The chart renders `extraObjects` through `tpl`, so `{{ $labels }}` in rules must be escaped.

## 2026-12-06: Private apps support multiple repos

**Decision (Simon):** The private apps hook (2026-11-29) handled one private repo. A second private repo is needed, and one of its apps pulls content from the repo at runtime with a git-sync sidecar, so it needs the deploy key inside its namespace.

**Changes:**
- `variables.tf`: `private_apps_repo_url`, `private_apps_path` and `private_apps_revision` are replaced by one map `private_apps_repos` (key → `url`, optional `path` = `deploy/argocd`, `revision` = `main`, `git_sync_namespaces` = `[]`). The key is a short DNS-safe name used in resource names. Empty map = off. The variable is not sensitive (only URLs and names); `private_apps_secrets` and `private_apps_registry_auth` are unchanged and still only take effect when at least one repo is configured.
- `argocd.tf`: per repo an ED25519 deploy key and an ArgoCD repository secret `argocd-repo-private-<key>` (was `argocd-repo-private-apps`). For each namespace in a repo's `git_sync_namespaces`, Terraform creates the namespace and a secret `git-sync-ssh-<key>` with data key `ssh` holding that repo's private deploy key.
- Root app: the bootstrap chart forwards a list `privateApps` (`{name, repoURL, path, targetRevision}`) into the root Application's `valuesObject`. `helm_release.argocd_root_app` passes it via `values` (a list can't go through `set`). `gitops/root-app/templates/private-apps.yaml` renders one Application `private-apps-<key>` per entry (was a single `private-apps`), still wave 7. Until Terraform is re-applied, a running cluster still passes the old single-map value; the template then renders the old `private-apps` Application, so pushing this change alone does not prune the existing apps.
- `outputs.tf`: `private_apps_deploy_key_public` is replaced by `private_apps_deploy_keys_public`, a map key → public key.

**Manual step after every rebuild:** add each public key from `terraform output -json private_apps_deploy_keys_public` to its repo as a read-only deploy key.

**Trade-off:** The git-sync secret reuses the ArgoCD deploy key instead of a separate key per consumer. It is read-only and scoped to one repo, and it saves a second manual deploy key step per rebuild.

**Follow-up (same day): optional `app_name`.** Renaming the existing `private-apps` Application would make ArgoCD prune it. With its `resources-finalizer` that cascades to everything it deployed, including a Postgres cluster CR, so the operator would delete the database. Each repo can therefore set `app_name` (default `private-apps-<key>`). The existing repo keeps `app_name = "private-apps"` in `terraform.tfvars`, so nothing is renamed or pruned. Rule: never rename a private app's Application on a running cluster.

## 2026-12-13: MinIO image built from source

**Problem:** `simon-frey.com/files/*` (incl. the podcast MP3s) returned 503 for 11 days. The minio pod was in `ImagePullBackOff`: `docker.io/minio/minio` no longer exists ("pull access denied, repository does not exist"). MinIO stopped publishing community images, `quay.io/minio/*` needs a login, and the `minio/minio` and `minio/mc` GitHub repos are archived. The pod had only kept running while a node still had `:latest` cached.

**Decision:** Build the image ourselves from the official upstream source, pinned to the final community releases (`minio` `RELEASE.2025-10-15T17-29-55Z`, `mc` `RELEASE.2025-08-13T08-35-41Z`). No third-party fork gets access to the data, and the on-disk format of the existing PVC stays compatible.

**Setup:**
- `docker/minio/Dockerfile`: multi-stage Go build of both binaries, alpine runtime. `minio` is the entrypoint; `mc` is included for the PostSync bucket job.
- `.github/workflows/minio-image.yaml`: builds, runs a smoke test (start server, create bucket, anonymous read, upload, public GET) and pushes `ghcr.io/simonfrey/hetzner_k8s/minio:<release>` and `:<sha>` on main.
- `gitops/apps/simon-frey-com-files/`: the Deployment and the PostSync Job use the pinned tag instead of `:latest`.

**Trade-off:** These releases get no more upstream security fixes. MinIO only serves public reads here and the console is behind `files-admin`. If that becomes a problem, migrate the bucket to a maintained S3 server (e.g. Garage or SeaweedFS) with `mc mirror`.

## 2026-12-18: Worker out of memory took simon-frey.com/blog and truecrimebayern.de down overnight

**Incident:** From 2026-12-17 ~19:00 UTC to 2026-12-18 ~04:00 UTC both sites were down or flapping. Worker `workers-577c…` ran out of memory: the kernel OOM killer fired 10–18 times per 10 minutes all night, and cilium-agent restarted 106 times, Traefik 79, MySQL 96, carrd 41/44. Every Cilium restart cuts pod networking for the whole node. All pods of both sites (WordPress, MySQL, nginx-cache, simon-frey-com-main, both carrd replicas) were on that node. The node went NotReady at 00:21, 01:19 and 03:13; after the last one its pods were evicted, restarted on the other worker and the sites came back. No manual intervention.

**Root cause:**
1. On 2026-12-13 ~19:00 the other worker (`workers-4c9c…`) restarted. All its pods moved to `577c` and never moved back: for four days `4c9c` had 0.2Gi memory requested and 3.7Gi free, `577c` had 6.3Gi requested on a 7.7Gi node with 400–900Mi free. The scheduler only places pods at start; nothing rebalances.
2. Memory requests were far below real usage (vmsingle 512Mi vs ~790Mi p95, chrome in certifiedsovereign 512Mi vs ~660Mi p95 and 1.3Gi peaks, WordPress, MySQL, Traefik without requests), so the scheduler saw room that wasn't there.
3. Workers had no `systemReserved`/`kubeReserved` and default eviction thresholds, so instead of the kubelet evicting pods early, the kernel OOM killer hit system pods (Cilium) at random.
4. kwatch and alertmanager ran on the same node and restarted too, so no alert got out.

**Changes:**
- `talos.tf`: workers (and kubevirt worker) get `systemReserved` 256Mi, `kubeReserved` 512Mi, `evictionHard memory.available<300Mi` and `evictionSoft <600Mi` (1m grace). The control plane scheduler gets a default soft topology spread (`maxSkew 1` per hostname, `ScheduleAnyway`) so replicas of one owner spread over nodes, also for private apps whose manifests aren't in this repo.
- `gitops/root-app/templates/descheduler.yaml` (new): descheduler 0.37.0 as a CronJob every 15 min with `LowNodeUtilization` (under 30% / over 60% memory requests), `RemoveDuplicates` and topology spread. `nodeFit: true`; pods with a PVC are not evicted because Hetzner volumes are bound to one location.
- Memory requests raised to the 7-day p95 plus headroom: vmsingle 1Gi (limit 1.5Gi), vmagent 192Mi, Grafana 192Mi, MySQL 512Mi, WordPress 448Mi, MinIO 192Mi, apache-php 160Mi, Traefik 192Mi (was none).

**Kept:** the `minAvailable: 1` PDBs on single-replica site pods (2026-03-06). The descheduler can't evict those, but it can move the large unprotected pods (Grafana, plausible, chrome, MinIO, …), which frees enough memory.

**Rollout note:** hcloud servers have `ignore_changes = [user_data]`, so the Talos changes apply to newly created workers (autoscaler) and on the next rebuild from scratch. Running nodes keep their old kubelet and scheduler config until then.

**Open:** carrd (truecrimebayern.de) and certifiedsovereign live in the private apps repo; their requests (chrome!) and an explicit spread for carrd's two replicas need to be set there.

## 2026-12-18: Remove KubeVirt and the Windows VM

**Decision (Simon):** The Windows Server VM (KubeVirt + CDI, browser RDP via Guacamole) is no longer needed. It was already off (`enable_windows_vm = false`, no kubevirt node, no ArgoCD apps), so this only removes code.

**Removed:**
- `gitops/apps/{kubevirt-operator,kubevirt-cr,cdi-operator,cdi-cr,windows}` and their root-app Application templates; `enableWindows` from the root-app/bootstrap values and `argocd.tf`.
- Terraform: `hcloud_server.kubevirt_worker`, `data.talos_machine_configuration.kubevirt_worker`, variables `enable_windows_vm` and `kubevirt_server_type`, the `windows` namespace/secret/configmaps, `random_password.windows_admin` and `random_password.guacamole`, outputs `kubevirt_worker_public_ip`, `windows_admin_password`, `guacamole_password`, and `templates/` (autounattend.xml, Guacamole user-mapping).
- `kubevirt.io` from the read-only debug ClusterRole (`manifests/read.yml`), the KubeVirt learnings from CLAUDE.md (TCG emulation, BIOS boot, virtio-scsi, CDI HTTP import; still in the entries above), and the Windows parts of README and `scripts/post-deploy.sh`.

**Live leftovers not managed by git:** the `cdis.cdi.kubevirt.io` and `kubevirts.kubevirt.io` CRDs, and two `Released` PVs (`windows/windows-os-disk` 50Gi, `windows/windows-iso` 10Gi, reclaim policy `Retain`) whose Hetzner volumes still exist. They disappear with the next rebuild from scratch, except the Hetzner volumes, which must be deleted in Hetzner.

## 2026-12-18: simon-frey-com-main uses the Recreate strategy

**Problem:** Rolling out the new memory requests left the new simon-frey-com-main pod stuck in `Init` with `Multi-Attach error` for the `links-cache` PVC. It is a ReadWriteOnce Hetzner volume; with `RollingUpdate` the new pod got scheduled on the other worker while the old pod still held the volume. The old pod kept serving, so there was no downtime, but every rollout that lands on another node deadlocks.

**Change:** `RollingUpdate` with `maxSurge: 0`, `maxUnavailable: 1` in `gitops/apps/simon-frey-com-main/deployment.yaml`: the old pod stops before the new one starts, like `Recreate`. A first attempt with `type: Recreate` failed in ArgoCD (`spec.strategy.rollingUpdate: Forbidden: may not be specified when strategy type is 'Recreate'`): under server-side apply the defaulted `rollingUpdate` fields of the existing Deployment stay. Trade-off: a few seconds of downtime on each rollout of the main site.

## 2026-12-18: simon-frey.com/gympass, studio overlap finder for fitness memberships

**Decision (Simon):** A page where you enter your own and your friends' fitness memberships (e.g. Urban Sports Club M, EGYM Wellpass) and see the studios where all of you can train. Before building it we searched for an existing tool that compares studios across providers and found none.

**Data sources** (details in `docker/gympass/README.md`): every provider's public studio finder has a JSON API, so no headless browser is needed.
- Urban Sports Club: `/de/studios-map` per plan (Essential/Classic/Premium/Max). The city is taken from the PHP session, not from `city_id`; the first scrape returned Berlin for every city. The scraper now loads `/de/venues?city_id=…` with a cookie jar first and checks the `cityId` in the response.
- EGYM Wellpass: `gymfinder.int.api.egym.com`, all gyms in one response. Plans: Wellpass and Plus1 (not tiers: Plus1 is the add-on for a partner, and only some venues accept it).
- Epassi (Hansefit): `api.epassi.com/fitness-discovery-service`, bounding box search, one plan.
- Wellhub: `/v4/search` with CryptoJS-encrypted parameters (passphrase from the site's public JS), max 200 nearest per point, so it runs as a quadtree. **Open:** the API answers 403 to the scraper's User-Agent (`… gympass-overlap/1.0 (+https://simon-frey.com/gympass)`), although the plan list endpoint works. We do not get around the block (no browser UA spoofing). The pipeline keeps going without Wellhub, and the page shows only providers that have data.
- ClassPass: credits instead of a fixed studio list, left out for now.

**Scope:** 15 large German cities (circle per city, `gympass/config.py`). USC and Wellhub have no country-wide query, and a city list keeps all providers comparable.

**Matching:** listings of two providers within 250 m are compared by name similarity and distance. Clear cases are decided by rules; unclear ones go in batches to the noirdoc LLM (`qwen/qwen3.8-27b-no-thinking`, OpenAI-compatible API). Answers are cached in `/data/llm-cache.json`, so each pair is asked only once across runs.

**Deployment:**
- `docker/gympass/`: Python image (stdlib + `cryptography`), Leaflet 1.9.4 baked in with a checksum (no third-party JS CDN; map tiles from openstreetmap.org). Built by `.github/workflows/gympass-image.yaml`, which runs the unit tests and a smoke test. ArgoCD Image Updater rolls out new `:latest` digests.
- `gitops/apps/gympass/`: one Deployment that serves `/gympass` and **rescrapes monthly in a background thread** (`GYMPASS_REFRESH_HOURS=720`: when `studios.json` on the PVC is older than 30 days). Simon wants the scraping to run monthly in the cluster on its own. It's not a CronJob: the data volume is ReadWriteOnce, and a CronJob pod on another node would deadlock with Multi-Attach. RWO volume, so `maxSurge: 0` (see the simon-frey-com-main entry). On setup from 0 the empty volume triggers the first scrape at pod start (~10 min, page shows "being generated" until then).
- Own Ingress for `simon-frey.com/gympass` → `gympass` service (longer prefix wins in Traefik). It bypasses nginx-cache, so the uncommitted local change to `configmap-nginx.yaml` is untouched; TLS uses the existing `simon-frey-com-tls` secret.
- Terraform: variable `gympass_noirdoc_api_key` (value only in the gitignored `terraform.tfvars`) → secret `gympass-secrets` in `simon-frey-com`. The Deployment marks it optional; without the key, unclear pairs stay unmatched.

**Follow-ups the same day (Simon):**
- Map always visible (OpenStreetMap via Leaflet, tiles shown in greyscale so the markers stand out), above the list on mobile, next to it on wide screens; it zooms to the current results.
- Bold sports look: black and white with a neon accent, heavy uppercase headlines, pill buttons, flat cards. System fonts only, no external assets.
- No city and no category filter: the page always shows all 15 cities and all categories; the search box matches studio name, address and city.
- App assets are cached for 5 minutes instead of a day, so a deploy shows up quickly; the Leaflet files under `vendor/` keep a day.
- Layout: no header; a slim configuration bar (people and memberships, "copy link" top right), below it the search and the result list on the left and a big map on the right. Condensed spacing throughout.
- Rollout: the ArgoCD Image Updater entry for gympass was removed. Image Updater only supports Kustomize and Helm apps; gympass (like langy) is a plain manifest directory, and both ImageUpdaters showed 0 matched apps. A deploy now bumps the `gympass/image-commit` pod annotation in `gitops/apps/gympass/deployment.yaml` to the commit whose image build finished; the new pod pulls `:latest` (`imagePullPolicy: Always`). Langy has the same problem and is not changed here.
- Design review along Refactoring UI: one spacing scale (4/8/12/16/24 px) and type scale (12/14/16/20/36 px), quieter secondary elements (categories, provider badges without borders, "Remove"/"Add membership" as muted links), the "You with …" line only when someone has several memberships, a map legend (marker color alone said nothing), a helpful empty state, and clicking a list card flies the map to the studio.
- Mobile first (Simon expects mostly phone use): one people card per row, inputs at 16px (iOS zooms smaller inputs on focus), tap targets of at least 44px, map above the list at about half the screen height; on desktop list left and sticky map right.
- Square edges instead of rounded corners (Simon prefers them). Only the round map markers stay round.
- One membership per person: nobody has two of these passes, so a person card is a single dropdown. Old shared links with several memberships per person keep only the first one.
- SEO: every pair of memberships from different providers with shared studios gets its own path, e.g. `/gympass/urban-sports-club-classic-vs-egym-wellpass/`, plus one page per city (`.../berlin/`). The server renders these from `web/index.html` (`gympass/seo.py`) with their own title, description, canonical URL, Open Graph tags, JSON-LD and a text section with the real numbers and studio names, so they are crawlable without JavaScript. The app picks the memberships (and the city as search text) up from the page. The footer links every comparison; `/gympass/sitemap.xml` lists all pages with the data date as lastmod. Same-provider pairs (USC Classic vs USC Premium) get no page: that is a plan comparison, not an overlap. Pages only exist for pairs that share at least one studio; unknown paths are a real 404. The sitemap is not in a root robots.txt (that belongs to the main site), so it has to be submitted in Google Search Console once.
- SEO text reworked after research (Google's "helpful, people-first content" guidance; programmatic pages survive only with real per-page data, templated filler and long lists count as thin/scaled content): no studio name lists any more. Each page answers its question in the first sentence ("Yes: N studios accept both"), then shows data only this tool has (share of each network that overlaps, top city, common studio types, how many more studios a plan upgrade adds), city links as chips and a short FAQ. The overview has a matrix of all pairs. City pages only exist from 10 shared studios on. The text is full width (main text and FAQ side by side) so it stays short.
- The footer links every comparison twice: as "X vs Y" and in the words of the target audience, "I have X, my friend has Y: where can we train?".
- Plausible: gympass pages load the same script as simon-frey.com (`data-domain="simon-frey.com"`, p.tools.simon-frey.com), so they show up as /gympass/... pages in the existing site.
- ArgoCD did not roll out the `gympass/image-commit` bump: the app stayed "Synced" although `kubectl diff --server-side` showed the new pod template annotation. ArgoCD's server-side diff missed the change. Fix in Git: the gympass Application sets `argocd.argoproj.io/compare-options: ServerSideDiff=false` (normal three-way diff, sync still uses server-side apply). If other apps show the same symptom, the same annotation helps there.
