# ============================================================================
# Variables
# ============================================================================

variable "hcloud_token" {
  description = "Hetzner Cloud API token"
  type        = string
  sensitive   = true

  validation {
    condition     = length(var.hcloud_token) >= 64
    error_message = "hcloud_token must be at least 64 characters (Hetzner API tokens are 64 chars)."
  }
}

variable "cluster_name" {
  description = "Name prefix for all resources"
  type        = string
  default     = "hetzner-k8s"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{0,38}[a-z0-9]$", var.cluster_name))
    error_message = "cluster_name must be lowercase alphanumeric with hyphens, start with letter, end with alphanumeric, max 40 chars."
  }
}

# ============================================================================
# Server Configuration
# ============================================================================

variable "server_type" {
  description = "Hetzner server type for worker nodes"
  type        = string
  default     = "cx23" # 2 vCPU, 4GB RAM

  validation {
    condition = contains([
      "cx23", "cx33", "cx43", "cx53",                       # Shared vCPU (Intel)
      "cpx11", "cpx21", "cpx31", "cpx41", "cpx51",          # Shared vCPU (AMD)
      "ccx13", "ccx23", "ccx33", "ccx43", "ccx53", "ccx63", # Dedicated vCPU
    ], var.server_type)
    error_message = "server_type must be a valid Hetzner Cloud server type."
  }
}

variable "cp_server_type" {
  description = "Hetzner server type for control plane node"
  type        = string
  default     = "cx33" # 2 vCPU, 8GB RAM

  validation {
    condition = contains([
      "cx23", "cx33", "cx43", "cx53",                       # Shared vCPU (Intel)
      "cpx11", "cpx21", "cpx31", "cpx41", "cpx51",          # Shared vCPU (AMD)
      "ccx13", "ccx23", "ccx33", "ccx43", "ccx53", "ccx63", # Dedicated vCPU
    ], var.cp_server_type)
    error_message = "cp_server_type must be a valid Hetzner Cloud server type."
  }
}

variable "control_plane_location" {
  description = "Location for control plane node"
  type        = string
  default     = "nbg1"
}

variable "worker_locations" {
  description = "Locations for worker nodes (autoscaler distributes round-robin)"
  type        = list(string)
  default     = ["nbg1", "hel1"]
}

variable "network_zone" {
  description = "Network zone for private network (eu-central covers fsn1, nbg1, hel1)"
  type        = string
  default     = "eu-central"
}

# ============================================================================
# Talos Configuration
# ============================================================================

variable "talos_version" {
  description = "Talos Linux version (must match the Packer-built image)"
  type        = string
  default     = "v1.12.0"
}

# ============================================================================
# WireGuard VPN Configuration
# ============================================================================

variable "wireguard_server_private_key" {
  description = "WireGuard server private key. Generate with: wg genkey"
  type        = string
  sensitive   = true

  validation {
    condition     = can(regex("^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=$", var.wireguard_server_private_key))
    error_message = "wireguard_server_private_key must be a valid WireGuard private key (44 chars, base64)."
  }
}

variable "wireguard_server_public_key" {
  description = "WireGuard server public key (derived from server private key). Generate with: echo '<private_key>' | wg pubkey"
  type        = string

  validation {
    condition     = can(regex("^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=$", var.wireguard_server_public_key))
    error_message = "wireguard_server_public_key must be a valid WireGuard public key (44 chars, base64)."
  }
}

variable "wireguard_client_public_key" {
  description = "Public key of the WireGuard client that will access the K8s API. Generate with: wg genkey | tee privatekey | wg pubkey > publickey"
  type        = string

  validation {
    condition     = can(regex("^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=$", var.wireguard_client_public_key))
    error_message = "wireguard_client_public_key must be a valid WireGuard public key (44 chars, base64)."
  }
}

variable "wireguard_client_private_key" {
  description = "Private key of the WireGuard client. Required for automated tunnel setup. Generate with: wg genkey"
  type        = string
  sensitive   = true

  validation {
    condition     = can(regex("^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=$", var.wireguard_client_private_key))
    error_message = "wireguard_client_private_key must be a valid WireGuard private key (44 chars, base64)."
  }
}

variable "wireguard_client_ip" {
  description = "IP address to assign to the WireGuard client within the VPN subnet"
  type        = string
  default     = "10.200.200.2"

  validation {
    condition     = can(cidrhost("10.200.200.0/24", tonumber(split(".", var.wireguard_client_ip)[3])))
    error_message = "wireguard_client_ip must be within 10.200.200.0/24 subnet."
  }
}

# ============================================================================
# Autoscaler Configuration
# ============================================================================

variable "autoscaler_min_nodes" {
  description = "Minimum number of worker nodes (can be 0)"
  type        = number
  default     = 1

  validation {
    condition     = var.autoscaler_min_nodes >= 0
    error_message = "autoscaler_min_nodes must be >= 0."
  }
}

variable "autoscaler_max_nodes" {
  description = "Maximum number of worker nodes"
  type        = number
  default     = 5

  validation {
    condition     = var.autoscaler_max_nodes >= 1 && var.autoscaler_max_nodes <= 100
    error_message = "autoscaler_max_nodes must be between 1 and 100."
  }
}

# ============================================================================
# Let's Encrypt Configuration
# ============================================================================

variable "letsencrypt_email" {
  description = "Email address for Let's Encrypt certificate registration"
  type        = string

  validation {
    condition     = can(regex("^[^@]+@[^@]+\\.[^@]+$", var.letsencrypt_email))
    error_message = "letsencrypt_email must be a valid email address."
  }
}

# ============================================================================
# Initial Worker Count (for manual scaling without autoscaler)
# ============================================================================

variable "initial_worker_count" {
  description = "Number of workers to create initially (0 if using autoscaler)"
  type        = number
  default     = 0
}

# ============================================================================
# GitOps / ArgoCD Configuration
# ============================================================================

variable "git_repo_url" {
  description = "Git repository URL for ArgoCD to sync from"
  type        = string
  default     = "https://github.com/simonfrey/hetzner_k8s.git"
}

variable "git_target_revision" {
  description = "Git branch/tag/commit for ArgoCD to track"
  type        = string
  default     = "main"
}

variable "enable_monitoring" {
  description = "Deploy kube-Okay Oprometheus-stack via ArgoCD"
  type        = bool
  default     = false
}

variable "enable_website" {
  description = "Deploy simon-frey.com website (main site + WordPress blog + MinIO files)"
  type        = bool
  default     = false
}

variable "enable_claude_code" {
  description = "Deploy persistent Claude Code pod with SSH for mutagen file sync"
  type        = bool
  default     = false
}

# ============================================================================
# kwatch Configuration
# ============================================================================

variable "langy_gemini_api_key" {
  description = "Google Gemini API key for langy app"
  type        = string
  sensitive   = true
}

variable "lists_noirdoc_api_key" {
  description = "noirdoc.de API key for the link summaries in Lists. Set its data residency to DE in the noirdoc portal. Empty: link previews without summaries."
  type        = string
  sensitive   = true
  default     = ""
}

variable "open_webui_noirdoc_api_key" {
  description = "noirdoc.de API key for Open WebUI (chat.tools.simon-frey.com). Empty: the chat has no working models."
  type        = string
  sensitive   = true
  default     = ""
}

variable "gympass_noirdoc_api_key" {
  description = "noirdoc.de API key for the gympass studio matcher (LLM for unclear matches). Empty: rule-based matching only."
  type        = string
  sensitive   = true
  default     = ""
}

variable "crosspoint_username" {
  description = "Username of the single CrossPoint Sync account (crosspoint.tools.simon-frey.com). Empty: no account is created."
  type        = string
  sensitive   = true
  default     = ""
}

variable "crosspoint_password" {
  description = "Password of the single CrossPoint Sync account."
  type        = string
  sensitive   = true
  default     = ""
}

# ============================================================================
# Private apps (optional)
# ============================================================================
# Workloads whose manifests must not be in this public repo. Each entry of
# `private_apps_repos` is a private git repo that ArgoCD syncs as an
# app-of-apps (the folder `path` holds ArgoCD Application manifests).
# Terraform generates a deploy key per repo and creates the namespaces and
# secrets those apps need. Set the values only in terraform.tfvars
# (git-ignored), so nothing about the apps ends up in git.

variable "private_apps_repos" {
  description = <<-EOT
    Private git repos with ArgoCD Applications, keyed by a short name (lowercase, DNS-safe; used in resource names).
    Per repo: url (SSH URL), path (folder with the Application manifests), revision (branch/tag/commit),
    git_sync_namespaces (namespaces that get a secret `git-sync-ssh-<key>` with data key `ssh` holding
    this repo's deploy key, for git-sync sidecars; Terraform creates these namespaces), app_name (name of
    the ArgoCD Application, default private-apps-<key>; set it to keep an existing Application's name, since
    renaming prunes the old one together with everything it deployed). Empty map = disabled.
  EOT
  type = map(object({
    url                 = string
    path                = optional(string, "deploy/argocd")
    revision            = optional(string, "main")
    git_sync_namespaces = optional(list(string), [])
    app_name            = optional(string)
  }))
  default = {}

  validation {
    condition     = alltrue([for k in keys(var.private_apps_repos) : can(regex("^[a-z0-9]([-a-z0-9]*[a-z0-9])?$", k))])
    error_message = "private_apps_repos keys must be lowercase DNS labels (a-z, 0-9, -)."
  }
}

variable "private_apps_secrets" {
  description = "Opaque secrets for private apps, keyed by secret name. Their namespaces are created by Terraform."
  type = map(object({
    namespace = string
    data      = map(string)
  }))
  default   = {}
  sensitive = true
}

variable "private_apps_registry_auth" {
  description = "Image pull credentials for private apps; each becomes a dockerconfigjson secret named registry-credentials in its namespace"
  type = list(object({
    namespace = string
    server    = string
    username  = string
    password  = string
  }))
  default   = []
  sensitive = true
}
