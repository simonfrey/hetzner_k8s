# ============================================================================
# Talos Linux: Secrets, Machine Configs, Bootstrap, Kubeconfig
# ============================================================================

# ============================================================================
# 1. Machine Secrets (cluster encryption/auth — replaces random_password, tls_private_key)
# ============================================================================

resource "talos_machine_secrets" "this" {
  talos_version = var.talos_version
}

# ============================================================================
# 2. Client Configuration (talosctl config)
# ============================================================================

data "talos_client_configuration" "this" {
  cluster_name         = var.cluster_name
  client_configuration = talos_machine_secrets.this.client_configuration
  endpoints            = ["127.0.0.1"]
  nodes                = ["127.0.0.1"]
}

# ============================================================================
# 3. Control Plane Machine Configuration
# ============================================================================

data "talos_machine_configuration" "controlplane" {
  cluster_name     = var.cluster_name
  machine_type     = "controlplane"
  cluster_endpoint = "https://10.0.1.1:6443"
  machine_secrets  = talos_machine_secrets.this.machine_secrets
  talos_version    = var.talos_version

  config_patches = [
    yamlencode({
      machine = {
        # WireGuard interface
        network = {
          interfaces = [
            {
              interface = "wg0"
              mtu       = 1420
              addresses = ["10.200.200.1/24"]
              wireguard = {
                privateKey = var.wireguard_server_private_key
                listenPort = 51820
                peers = [
                  {
                    publicKey  = var.wireguard_client_public_key
                    allowedIPs = ["${var.wireguard_client_ip}/32"]
                  }
                ]
              }
            }
          ]
        }
        # Hetzner NTP servers
        time = {
          servers = [
            "ntp1.hetzner.de"
            , "ntp2.hetzner.com"
            , "ntp3.hetzner.net"
          ]
        }
        # certSANs for API access via WireGuard and internal
        certSANs = [
          "10.0.1.1"
          , "10.200.200.1"
          , "127.0.0.1"
        ]
      }
      cluster = {
        # No built-in CNI — Cilium installed via post-deploy
        network = {
          cni = {
            name = "none"
          }
        }
        # Cilium replaces kube-proxy
        proxy = {
          disabled = true
        }
        # External cloud provider (Hetzner CCM)
        externalCloudProvider = {
          enabled = true
        }
        # Control plane is tainted NoSchedule; only infra pods with tolerations run here
        allowSchedulingOnControlPlanes = false
        # Spread pods of the same owner across nodes by default (soft), also for
        # workloads whose manifests we don't control (private apps). The built-in
        # default (maxSkew 5 per host) let both replicas of an app land on one node.
        scheduler = {
          config = {
            apiVersion = "kubescheduler.config.k8s.io/v1"
            kind       = "KubeSchedulerConfiguration"
            profiles = [
              {
                schedulerName = "default-scheduler"
                pluginConfig = [
                  {
                    name = "PodTopologySpread"
                    args = {
                      defaultingType = "List"
                      defaultConstraints = [
                        {
                          maxSkew           = 1
                          topologyKey       = "kubernetes.io/hostname"
                          whenUnsatisfiable = "ScheduleAnyway"
                        }
                      ]
                    }
                  }
                ]
              }
            ]
          }
        }
        # Advertise etcd on private network
        etcd = {
          advertisedSubnets = ["10.0.1.0/24"]
        }
        # Inline manifest: hcloud secret for CCM/CSI
        inlineManifests = [
          {
            name = "hcloud-secret"
            contents = yamlencode({
              apiVersion = "v1"
              kind       = "Secret"
              metadata = {
                name      = "hcloud"
                namespace = "kube-system"
              }
              stringData = {
                token   = var.hcloud_token
                network = "${var.cluster_name}-network"
              }
            })
          }
        ]
      }
    })
  ]
}

# ============================================================================
# 3b. Kubelet resource protection (all workers)
# ============================================================================
# Reserve memory for the OS and Kubernetes daemons and let the kubelet evict
# pods before the kernel OOM killer fires. Without this, a worker that was
# overcommitted ran out of memory on 2026-12-17: the OOM killer hit
# cilium-agent (106 restarts), which cut networking for every pod on the node
# and took simon-frey.com/blog and truecrimebayern.de down overnight.
# Allocatable on a cx33 (7.7Gi): 7.7Gi - 256Mi - 512Mi - 300Mi ~= 6.6Gi.
locals {
  worker_kubelet_extra_config = {
    systemReserved = {
      cpu                 = "100m"
      memory              = "256Mi"
      "ephemeral-storage" = "256Mi"
      pid                 = "100"
    }
    kubeReserved = {
      cpu    = "100m"
      memory = "512Mi"
    }
    evictionHard = {
      "memory.available"  = "300Mi"
      "nodefs.available"  = "10%"
      "imagefs.available" = "15%"
    }
    evictionSoft = {
      "memory.available" = "600Mi"
    }
    evictionSoftGracePeriod = {
      "memory.available" = "1m"
    }
    evictionMaxPodGracePeriod = 60
  }
}

# ============================================================================
# 4. Worker Machine Configuration
# ============================================================================

data "talos_machine_configuration" "worker" {
  cluster_name     = var.cluster_name
  machine_type     = "worker"
  cluster_endpoint = "https://10.0.1.1:6443"
  machine_secrets  = talos_machine_secrets.this.machine_secrets
  talos_version    = var.talos_version

  config_patches = [
    yamlencode({
      machine = {
        time = {
          servers = [
            "ntp1.hetzner.de"
            , "ntp2.hetzner.com"
            , "ntp3.hetzner.net"
          ]
        }
        kubelet = {
          extraConfig = local.worker_kubelet_extra_config
        }
      }
      cluster = {
        network = {
          cni = {
            name = "none"
          }
        }
        proxy = {
          disabled = true
        }
        externalCloudProvider = {
          enabled = true
        }
      }
    })
  ]
}

# ============================================================================
# 4b. KubeVirt Worker Machine Configuration (taint + label)
# ============================================================================

data "talos_machine_configuration" "kubevirt_worker" {
  cluster_name     = var.cluster_name
  machine_type     = "worker"
  cluster_endpoint = "https://10.0.1.1:6443"
  machine_secrets  = talos_machine_secrets.this.machine_secrets
  talos_version    = var.talos_version

  config_patches = [
    yamlencode({
      machine = {
        time = {
          servers = [
            "ntp1.hetzner.de"
            , "ntp2.hetzner.com"
            , "ntp3.hetzner.net"
          ]
        }
        kubelet = {
          extraArgs = {
            register-with-taints = "kubevirt=true:NoSchedule"
            node-labels          = "kubevirt=true"
          }
          extraConfig = local.worker_kubelet_extra_config
          nodeIP = {
            validSubnets = ["10.0.1.0/24"]
          }
        }
      }
      cluster = {
        network = {
          cni = {
            name = "none"
          }
        }
        proxy = {
          disabled = true
        }
        externalCloudProvider = {
          enabled = true
        }
      }
    })
  ]
}

# ============================================================================
# 5. Bootstrap (initializes etcd — via WireGuard tunnel)
# ============================================================================

resource "talos_machine_bootstrap" "this" {
  depends_on = [null_resource.wireguard_tunnel]

  node                 = "127.0.0.1"
  endpoint             = "127.0.0.1"
  client_configuration = talos_machine_secrets.this.client_configuration

  timeouts = {
    create = "10m"
  }
}

# ============================================================================
# 6. Cluster Kubeconfig (via WireGuard tunnel)
# ============================================================================

resource "talos_cluster_kubeconfig" "this" {
  depends_on = [talos_machine_bootstrap.this]

  node                 = "127.0.0.1"
  endpoint             = "127.0.0.1"
  client_configuration = talos_machine_secrets.this.client_configuration

  timeouts = {
    read = "10m"
  }
}
