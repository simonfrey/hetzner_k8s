# ============================================================================
# ArgoCD GitOps Bootstrap
# Installs Cilium (CNI) + ArgoCD + root Application + secrets/configmaps
# Everything else is managed by ArgoCD from gitops/ directory
# ============================================================================

# ============================================================================
# A) Wait for Kubernetes API to be ready
# After talos_machine_bootstrap, the API server is still initializing.
# Helm/Kubernetes providers will TLS-timeout if we don't wait.
# ============================================================================

resource "null_resource" "wait_for_k8s_api" {
  depends_on = [talos_cluster_kubeconfig.this]

  provisioner "local-exec" {
    command     = <<-EOF
      echo "Waiting for Kubernetes API to be ready..."
      for i in $(seq 1 60); do
        if curl -sk https://127.0.0.1:6443/version >/dev/null 2>&1; then
          echo "Kubernetes API is ready"
          exit 0
        fi
        sleep 5
      done
      echo "ERROR: Kubernetes API not ready after 5 minutes" >&2
      exit 1
    EOF
    interpreter = ["bash", "-c"]
  }
}

# ============================================================================
# B) Cilium CNI — nodes are NotReady without it, must be first
# ============================================================================

resource "helm_release" "cilium" {
  name             = "cilium"
  namespace        = "kube-system"
  repository       = "https://helm.cilium.io/"
  chart            = "cilium"
  version          = "1.19.0"
  create_namespace = false
  wait             = true
  timeout          = 600

  set {
    name  = "ipam.mode"
    value = "kubernetes"
  }
  set {
    name  = "k8sServiceHost"
    value = "localhost"
  }
  set {
    name  = "k8sServicePort"
    value = "7445"
  }
  set {
    name  = "kubeProxyReplacement"
    value = "true"
  }
  set {
    name  = "cgroup.autoMount.enabled"
    value = "false"
  }
  set {
    name  = "cgroup.hostRoot"
    value = "/sys/fs/cgroup"
  }
  set {
    name  = "securityContext.capabilities.ciliumAgent"
    value = "{CHOWN,KILL,NET_ADMIN,NET_RAW,IPC_LOCK,SYS_ADMIN,SYS_RESOURCE,DAC_OVERRIDE,FOWNER,SETGID,SETUID}"
  }
  set {
    name  = "securityContext.capabilities.cleanCiliumState"
    value = "{NET_ADMIN,SYS_ADMIN,SYS_RESOURCE}"
  }

  depends_on = [null_resource.wait_for_k8s_api]
}

# ============================================================================
# B2) Wait for CoreDNS — needed before any image pull from external registries
# Cilium provides pod networking, but CoreDNS pods may still be starting.
# Without DNS, pre-install hook Jobs fail with ImagePullBackOff.
# ============================================================================

resource "null_resource" "wait_for_coredns" {
  depends_on = [helm_release.cilium]

  provisioner "local-exec" {
    command     = <<-EOF
      TMPKUBECONFIG=$(mktemp)
      trap "rm -f $TMPKUBECONFIG" EXIT
      echo "$KUBECONFIG_RAW" > "$TMPKUBECONFIG"
      sed -i 's|server: https://10\.0\.1\.1:6443|server: https://127.0.0.1:6443|g' "$TMPKUBECONFIG"
      export KUBECONFIG="$TMPKUBECONFIG"

      echo "Waiting for CoreDNS to be ready..."
      for i in $(seq 1 60); do
        READY=$(kubectl get deploy coredns -n kube-system -o jsonpath='{.status.readyReplicas}' 2>/dev/null)
        if [ "$READY" != "" ] && [ "$READY" -ge 1 ] 2>/dev/null; then
          echo "CoreDNS is ready ($READY replicas)"
          exit 0
        fi
        echo "  CoreDNS not ready yet (attempt $i/60)..."
        sleep 5
      done
      echo "ERROR: CoreDNS not ready after 5 minutes" >&2
      exit 1
    EOF
    interpreter = ["bash", "-c"]
    environment = {
      KUBECONFIG_RAW = talos_cluster_kubeconfig.this.kubeconfig_raw
    }
  }
}

# ============================================================================
# C) ArgoCD — GitOps controller
# ============================================================================

resource "helm_release" "argocd" {
  name             = "argocd"
  namespace        = "argocd"
  repository       = "https://argoproj.github.io/argo-helm"
  chart            = "argo-cd"
  version          = "7.8.13"
  create_namespace = true
  wait             = true
  timeout          = 600

  # Tolerations: ArgoCD must schedule before CCM initializes nodes
  # (cloud-provider taint) and on control-plane if workers scale to 0.
  values = [yamlencode({
    global = {
      tolerations = [
        {
          key      = "node-role.kubernetes.io/control-plane"
          operator = "Exists"
          effect   = "NoSchedule"
        },
        {
          key      = "node.cloudprovider.kubernetes.io/uninitialized"
          operator = "Exists"
          effect   = "NoSchedule"
        }
      ]
    }
  })]

  # Enable server-side diff globally — ArgoCD's built-in K8s schema
  # doesn't know about fields added in K8s 1.33+ (e.g. .status.terminatingReplicas),
  # causing ComparisonError on client-side diff.
  set {
    name  = "configs.params.controller\\.diff\\.server\\.side"
    value = "true"
  }

  # Server runs insecure (Traefik handles TLS if exposed)
  set {
    name  = "configs.params.server\\.insecure"
    value = "true"
  }

  # Disable unused components
  set {
    name  = "dex.enabled"
    value = "false"
  }
  set {
    name  = "notifications.enabled"
    value = "false"
  }

  depends_on = [null_resource.wait_for_coredns]
}

# ============================================================================
# C) Random passwords for Grafana
# ============================================================================

resource "random_password" "grafana" {
  length  = 24
  special = true
}

# Random Grafana admin login (not "admin"), prefixed with a letter
resource "random_string" "grafana_admin_user" {
  length  = 12
  upper   = false
  special = false
}

# Traefik basicAuth in front of the public Grafana
resource "random_string" "grafana_basic_auth_user" {
  length  = 12
  upper   = false
  special = false
}

resource "random_password" "grafana_basic_auth" {
  length  = 24
  special = false
}

resource "random_password" "browsh" {
  length  = 24
  special = false
}

# ============================================================================
# D) Namespaces and Secrets
# ============================================================================

# --- cluster-autoscaler ---

resource "kubernetes_namespace" "cluster_autoscaler" {
  metadata {
    name = "cluster-autoscaler"
    labels = {
      "pod-security.kubernetes.io/enforce" = "baseline"
    }
  }

  depends_on = [helm_release.cilium]
}

resource "kubernetes_secret" "hcloud_autoscaler" {
  metadata {
    name      = "hcloud-autoscaler"
    namespace = kubernetes_namespace.cluster_autoscaler.metadata[0].name
  }

  data = {
    token      = var.hcloud_token
    cloud-init = base64encode(data.talos_machine_configuration.worker.machine_configuration)
    network    = "${var.cluster_name}-network"
    firewall   = "${var.cluster_name}-fw"
    image      = data.hcloud_image.talos.id
  }
}

# --- browsh ---

resource "kubernetes_namespace" "browsh" {
  metadata {
    name = "browsh"
  }

  depends_on = [helm_release.cilium]
}

resource "kubernetes_secret" "browsh_basic_auth" {
  metadata {
    name      = "browsh-basic-auth"
    namespace = kubernetes_namespace.browsh.metadata[0].name
  }

  data = {
    users = "simon:${bcrypt(random_password.browsh.result)}"
  }

  lifecycle {
    ignore_changes = [data]
  }
}

# --- crosspoint (CrossPoint Sync, crosspoint.tools.simon-frey.com) ---
# One account from terraform.tfvars, created by the Deployment's init container;
# public signup stays disabled (gitops/apps/crosspoint/).

resource "kubernetes_namespace" "crosspoint" {
  metadata {
    name = "crosspoint"
  }

  depends_on = [helm_release.cilium]
}

# Encrypts stored connector logins and signs web sessions. Changing it makes
# linked services unreadable, but a setup from 0 starts with an empty DB anyway.
resource "random_id" "crosspoint_token_enc_key" {
  byte_length = 32
}

resource "kubernetes_secret" "crosspoint_secrets" {
  metadata {
    name      = "crosspoint-secrets"
    namespace = kubernetes_namespace.crosspoint.metadata[0].name
  }

  data = {
    username      = var.crosspoint_username
    password      = var.crosspoint_password
    token-enc-key = random_id.crosspoint_token_enc_key.hex
  }
}

# --- lists (outliner, list.tools.simon-frey.com) ---
# Needs the MinIO of simon-frey.com for attachments and backups, so it is only
# deployed together with the website.

resource "kubernetes_namespace" "lists" {
  count = var.enable_website ? 1 : 0

  metadata {
    name = "lists"
  }

  depends_on = [helm_release.cilium]
}

resource "random_password" "lists" {
  count   = var.enable_website ? 1 : 0
  length  = 24
  special = false
}

resource "random_password" "lists_s3" {
  count   = var.enable_website ? 1 : 0
  length  = 32 # MinIO allows at most 40
  special = false
}

# simon-frey.com/links reads its list with this key. It opens that list only.
resource "random_password" "lists_links" {
  count   = var.enable_website ? 1 : 0
  length  = 40
  special = false
}

resource "kubernetes_secret" "lists_links" {
  count = var.enable_website ? 1 : 0

  metadata {
    name      = "lists-links"
    namespace = kubernetes_namespace.simon_frey_com[0].metadata[0].name
  }

  data = {
    key = random_password.lists_links[0].result
  }
}

resource "kubernetes_secret" "lists_secrets" {
  count = var.enable_website ? 1 : 0

  metadata {
    name      = "lists-secrets"
    namespace = kubernetes_namespace.lists[0].metadata[0].name
  }

  data = {
    password      = random_password.lists[0].result
    s3-secret-key = random_password.lists_s3[0].result
    links-key     = random_password.lists_links[0].result

    noirdoc-api-key = var.lists_noirdoc_api_key
  }
}

# Same key for the job that creates the bucket and its user in MinIO.
resource "kubernetes_secret" "lists_s3" {
  count = var.enable_website ? 1 : 0

  metadata {
    name      = "lists-s3"
    namespace = kubernetes_namespace.simon_frey_com[0].metadata[0].name
  }

  data = {
    secret-key = random_password.lists_s3[0].result
  }
}

# --- open-webui (chat.tools.simon-frey.com) ---
# Two logins: basic auth in nginx ("gate"), then the Open WebUI account.

resource "kubernetes_namespace" "open_webui" {
  metadata {
    name = "open-webui"
  }

  depends_on = [helm_release.cilium]
}

resource "random_string" "open_webui_user" {
  for_each = toset(["gate", "admin", "daily"])
  length   = 12
  upper    = false
  special  = false
}

resource "random_password" "open_webui" {
  for_each = toset(["gate", "admin", "daily"])
  length   = 32
  special  = false
}

# Not random_id: Terraform prints its value. Lowercase, because nginx compares
# the cookie without regard to case.
resource "random_password" "open_webui_keys" {
  for_each = toset(["cookie", "secret_key"])
  length   = 64
  upper    = false
  special  = false
}

locals {
  # Login names, not real mailboxes. The prefix is there because of names that
  # start with a digit.
  open_webui_users = {
    gate  = "u${random_string.open_webui_user["gate"].result}"
    admin = "u${random_string.open_webui_user["admin"].result}@chat.invalid"
    daily = "u${random_string.open_webui_user["daily"].result}@chat.invalid"
  }
}

resource "kubernetes_secret" "open_webui_gate" {
  metadata {
    name      = "open-webui-gate"
    namespace = kubernetes_namespace.open_webui.metadata[0].name
  }

  data = {
    users  = "${local.open_webui_users.gate}:${random_password.open_webui["gate"].bcrypt_hash}"
    cookie = random_password.open_webui_keys["cookie"].result
  }
}

resource "kubernetes_secret" "open_webui_secrets" {
  metadata {
    name      = "open-webui-secrets"
    namespace = kubernetes_namespace.open_webui.metadata[0].name
  }

  data = {
    secret-key      = random_password.open_webui_keys["secret_key"].result
    admin-email     = local.open_webui_users.admin
    admin-password  = random_password.open_webui["admin"].result
    user-email      = local.open_webui_users.daily
    user-password   = random_password.open_webui["daily"].result
    noirdoc-api-key = var.open_webui_noirdoc_api_key
  }
}

# --- kwatch ---

resource "kubernetes_namespace" "kwatch" {
  metadata {
    name = "kwatch"
    labels = {
      "argocd.argoproj.io/instance" = "kwatch"
    }
  }

  depends_on = [helm_release.cilium]
}

# kwatch config (Telegram token) is the manually created "kwatch-config"
# secret, see scripts/create-alerting-secrets.sh

# --- monitoring ---

resource "kubernetes_namespace" "monitoring" {
  count = var.enable_monitoring ? 1 : 0

  metadata {
    name = "monitoring"
    labels = {
      "pod-security.kubernetes.io/enforce" = "privileged"
    }
  }

  depends_on = [helm_release.cilium]
}

resource "kubernetes_secret" "grafana_admin" {
  count = var.enable_monitoring ? 1 : 0

  metadata {
    name      = "grafana-admin"
    namespace = kubernetes_namespace.monitoring[0].metadata[0].name
  }

  data = {
    admin-user     = "g${random_string.grafana_admin_user.result}"
    admin-password = random_password.grafana.result
  }
}

resource "kubernetes_secret" "grafana_basic_auth" {
  count = var.enable_monitoring ? 1 : 0

  metadata {
    name      = "grafana-basic-auth"
    namespace = kubernetes_namespace.monitoring[0].metadata[0].name
  }

  data = {
    users = "u${random_string.grafana_basic_auth_user.result}:${bcrypt(random_password.grafana_basic_auth.result)}"
  }

  lifecycle {
    ignore_changes = [data]
  }
}

# ============================================================================
# F) Root Application (app-of-apps entry point)
# Uses a local Helm chart instead of kubernetes_manifest because
# kubernetes_manifest connects to the API during plan (fails on fresh clusters).
# ============================================================================

resource "helm_release" "argocd_root_app" {
  name      = "root-app"
  namespace = "argocd"
  chart     = "${path.module}/gitops/bootstrap"
  wait      = false # ArgoCD Application is async — don't block on it

  set {
    name  = "clusterName"
    value = var.cluster_name
  }
  set {
    name  = "letsencryptEmail"
    value = var.letsencrypt_email
  }
  set {
    name  = "repoURL"
    value = var.git_repo_url
  }
  set {
    name  = "targetRevision"
    value = var.git_target_revision
  }
  set {
    name  = "enableMonitoring"
    value = tostring(var.enable_monitoring)
  }
  set {
    name  = "enableWebsite"
    value = tostring(var.enable_website)
  }
  set {
    name  = "enableClaudeCode"
    value = tostring(var.enable_claude_code)
  }

  # A list can't be passed via `set`, so the private app repos go in as values.
  values = [yamlencode({
    privateApps = [for name, repo in var.private_apps_repos : {
      name           = name
      appName        = coalesce(repo.app_name, "private-apps-${name}")
      repoURL        = repo.url
      path           = repo.path
      targetRevision = repo.revision
    }]
  })]

  depends_on = [helm_release.argocd]
}

# ============================================================================
# G) Claude Code — namespace
# ============================================================================

resource "kubernetes_namespace" "claude_code" {
  count = var.enable_claude_code ? 1 : 0

  metadata {
    name = "claude-code"
  }

  depends_on = [helm_release.cilium]
}

# ============================================================================
# H) simon-frey.com website — SSH deploy key + secrets
# ============================================================================

# SSH keypair for ArgoCD to access the private simonfrey/simon-frey.com repo
resource "tls_private_key" "website_deploy_key" {
  count     = var.enable_website ? 1 : 0
  algorithm = "ED25519"
}

# ArgoCD repo credential — tells ArgoCD how to clone the private repo
resource "kubernetes_secret" "argocd_repo_website" {
  count = var.enable_website ? 1 : 0

  metadata {
    name      = "argocd-repo-simon-frey-com"
    namespace = "argocd"
    labels = {
      "argocd.argoproj.io/secret-type" = "repository"
    }
  }

  data = {
    type          = "git"
    url           = "git@github.com:simonfrey/simon-frey.com.git"
    sshPrivateKey = tls_private_key.website_deploy_key[0].private_key_openssh
  }

  depends_on = [helm_release.argocd]
}

# --- simon-frey-com namespace and secrets ---

resource "kubernetes_namespace" "simon_frey_com" {
  count = var.enable_website ? 1 : 0

  metadata {
    name = "simon-frey-com"
  }

  depends_on = [helm_release.cilium]
}

# WordPress MySQL passwords
resource "random_password" "mysql_root" {
  count   = var.enable_website ? 1 : 0
  length  = 24
  special = false
}

resource "random_password" "wordpress_db" {
  count   = var.enable_website ? 1 : 0
  length  = 24
  special = false
}

resource "kubernetes_secret" "wordpress_db_credentials" {
  count = var.enable_website ? 1 : 0

  metadata {
    name      = "wordpress-db-credentials"
    namespace = kubernetes_namespace.simon_frey_com[0].metadata[0].name
  }

  data = {
    mysql-root-password = random_password.mysql_root[0].result
    mysql-password      = random_password.wordpress_db[0].result
    mysql-database      = "wordpress"
    mysql-user          = "wordpress"
  }
}

# MinIO credentials
resource "random_password" "minio_root" {
  count   = var.enable_website ? 1 : 0
  length  = 24
  special = false
}

resource "kubernetes_secret" "minio_credentials" {
  count = var.enable_website ? 1 : 0

  metadata {
    name      = "minio-credentials"
    namespace = kubernetes_namespace.simon_frey_com[0].metadata[0].name
  }

  data = {
    root-user     = "admin"
    root-password = random_password.minio_root[0].result
  }
}

# SSH private key secret for git-sync sidecar in the main site pod
resource "kubernetes_secret" "website_git_sync_ssh" {
  count = var.enable_website ? 1 : 0

  metadata {
    name      = "git-sync-ssh"
    namespace = kubernetes_namespace.simon_frey_com[0].metadata[0].name
  }

  data = {
    ssh = tls_private_key.website_deploy_key[0].private_key_openssh
  }
}

# ============================================================================
# Langy — secrets (JWT + Gemini API key)
# ============================================================================

resource "random_password" "langy_jwt" {
  length  = 64
  special = true
}

resource "kubernetes_secret" "langy_secrets" {
  metadata {
    name      = "langy-secrets"
    namespace = kubernetes_namespace.simon_frey_com[0].metadata[0].name
  }

  data = {
    jwt-secret     = random_password.langy_jwt.result
    gemini-api-key = var.langy_gemini_api_key
  }

  depends_on = [kubernetes_namespace.simon_frey_com]
}

# ============================================================================
# Gympass (simon-frey.com/gemeinsam-trainieren) — noirdoc LLM key for studio matching
# ============================================================================

resource "kubernetes_secret" "gympass_secrets" {
  count = var.enable_website ? 1 : 0

  metadata {
    name      = "gympass-secrets"
    namespace = kubernetes_namespace.simon_frey_com[0].metadata[0].name
  }

  data = {
    noirdoc-api-key = var.gympass_noirdoc_api_key
  }

  depends_on = [kubernetes_namespace.simon_frey_com]
}

# ============================================================================
# I) Plausible Analytics — namespace + secrets
# ============================================================================

resource "kubernetes_namespace" "plausible" {
  metadata {
    name = "plausible"
  }

  depends_on = [helm_release.cilium]
}

resource "random_password" "plausible_clickhouse" {
  length  = 24
  special = false
}

resource "random_password" "plausible_secret_key" {
  length  = 64
  special = false
}

resource "random_password" "plausible_totp_vault" {
  length  = 32
  special = false
}

resource "kubernetes_secret" "plausible_credentials" {
  metadata {
    name      = "plausible-credentials"
    namespace = kubernetes_namespace.plausible.metadata[0].name
  }

  data = {
    SECRET_KEY_BASE     = base64encode(random_password.plausible_secret_key.result)
    TOTP_VAULT_KEY      = base64encode(random_password.plausible_totp_vault.result)
    CLICKHOUSE_PASSWORD = random_password.plausible_clickhouse.result
  }
}


# ============================================================================
# Private apps — deploy key, repo credential, namespaces and secrets
# ============================================================================
# Generic hook for workloads kept in private repos (see variables.tf). The
# root-app renders one Application "private-apps-<key>" per configured repo.

locals {
  private_apps_enabled = length(var.private_apps_repos) > 0

  # One entry per (repo, namespace) pair that gets a git-sync SSH secret.
  private_apps_git_sync = local.private_apps_enabled ? {
    for pair in flatten([
      for key, repo in var.private_apps_repos : [
        for ns in repo.git_sync_namespaces : { key = key, namespace = ns }
      ]
    ]) : "${pair.key}/${pair.namespace}" => pair
  } : {}

  # Names only (not the secret values), so they can be for_each keys.
  private_apps_secret_names        = local.private_apps_enabled ? nonsensitive(toset(keys(var.private_apps_secrets))) : toset([])
  private_apps_registry_namespaces = local.private_apps_enabled ? nonsensitive(toset([for r in var.private_apps_registry_auth : r.namespace])) : toset([])
  private_apps_namespaces = local.private_apps_enabled ? toset(concat(
    nonsensitive([for s in var.private_apps_secrets : s.namespace]),
    nonsensitive([for r in var.private_apps_registry_auth : r.namespace]),
    [for p in local.private_apps_git_sync : p.namespace],
  )) : toset([])

  private_apps_registry_by_ns = { for r in var.private_apps_registry_auth : r.namespace => r }
}

# SSH keypair per repo for ArgoCD to read it. Add each public key
# (terraform output -json private_apps_deploy_keys_public) as a read-only
# deploy key to its repo.
resource "tls_private_key" "private_apps_deploy_key" {
  for_each  = var.private_apps_repos
  algorithm = "ED25519"
}

resource "kubernetes_secret" "argocd_repo_private_apps" {
  for_each = var.private_apps_repos

  metadata {
    name      = "argocd-repo-private-${each.key}"
    namespace = "argocd"
    labels = {
      "argocd.argoproj.io/secret-type" = "repository"
    }
  }

  data = {
    type          = "git"
    url           = each.value.url
    sshPrivateKey = tls_private_key.private_apps_deploy_key[each.key].private_key_openssh
  }

  depends_on = [helm_release.argocd]
}

resource "kubernetes_namespace" "private_apps" {
  for_each = local.private_apps_namespaces

  metadata {
    name = each.value
  }

  depends_on = [helm_release.cilium]
}

resource "kubernetes_secret" "private_apps" {
  for_each = local.private_apps_secret_names

  metadata {
    name      = each.value
    namespace = kubernetes_namespace.private_apps[var.private_apps_secrets[each.value].namespace].metadata[0].name
  }

  data = var.private_apps_secrets[each.value].data
}

resource "kubernetes_secret" "private_apps_registry" {
  for_each = local.private_apps_registry_namespaces

  metadata {
    name      = "registry-credentials"
    namespace = kubernetes_namespace.private_apps[each.value].metadata[0].name
  }

  type = "kubernetes.io/dockerconfigjson"

  data = {
    ".dockerconfigjson" = jsonencode({
      auths = {
        (local.private_apps_registry_by_ns[each.value].server) = {
          auth = base64encode("${local.private_apps_registry_by_ns[each.value].username}:${local.private_apps_registry_by_ns[each.value].password}")
        }
      }
    })
  }
}

# The repo's deploy key for git-sync sidecars (apps that pull content from
# the private repo at runtime). Secret `git-sync-ssh-<key>`, data key `ssh`.
resource "kubernetes_secret" "private_apps_git_sync" {
  for_each = local.private_apps_git_sync

  metadata {
    name      = "git-sync-ssh-${each.value.key}"
    namespace = kubernetes_namespace.private_apps[each.value.namespace].metadata[0].name
  }

  data = {
    ssh = tls_private_key.private_apps_deploy_key[each.value.key].private_key_openssh
  }
}
