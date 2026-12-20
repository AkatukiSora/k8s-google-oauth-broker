# k8s-google-oauth-broker Helm chart

A generic Helm chart for running the [Google OAuth token broker](https://github.com/AkatukiSora/k8s-google-oauth-broker) in Kubernetes. The broker creates and validates its mutable runtime-state Secret at startup, records its Deployment as the owner, and exposes the OAuth callback on a separate listener from its internal API.

## Requirements

- Kubernetes 1.19 or later for `networking.k8s.io/v1` Ingress support
- Helm 3.12 or later
- A Google OAuth 2.0 client of type **Web application**
- An ingress controller and TLS Secret if public OAuth callback ingress is enabled
- A CNI that enforces Kubernetes NetworkPolicy, or Cilium when using the Cilium policy mode

The Ingress path type defaults to `Exact`; set `ingress.pathType` to `Prefix` or `ImplementationSpecific` only when your controller does not support `Exact`. The broker accepts only `GET /oauth/callback` and returns 404 for other paths.

The repository release workflow publishes the multi-architecture image and this chart to GitHub Container Registry for version tags. A successful tag workflow is required before either artifact should be treated as available.

## Versioned releases

Releases are started by pushing a SemVer tag on a commit already present on `master`, such as `v1.2.3` or the initial `v0.1.0`. A prerelease may use a suffix such as `v1.2.3-rc.1`; optional SemVer build metadata is retained in the chart version and `appVersion`. Docker image tags replace `+` in build metadata with `_`, matching Helm's OCI tag convention.

After the tag is pushed, GitHub Actions runs the Go, Helm, schema, secret, and multi-architecture build checks. Pull requests and branch pushes never publish packages. Only the version-tag release job can write to GitHub Packages, and it publishes after the release commit is confirmed to be on `master`.

For a stable tag such as `v1.2.3`, the image is published with `v1`, `v1.2`, `v1.2.3`, and `latest` tags. A prerelease such as `v1.2.3-rc.1` receives only that exact image tag. Major version zero is retained: `v0.1.0` also updates `v0` and `v0.1`.

The chart version and `appVersion` omit the leading `v`. The release job builds and publishes the image for `linux/amd64` and `linux/arm64`, then inserts the resulting multi-architecture image digest into a temporary chart copy before packaging and publishing it as `oci://ghcr.io/akatukisora/charts/k8s-google-oauth-broker`. The source chart keeps its local development version and an empty image digest.

To publish a release, merge the reviewed release commit to `master`, create and push its `v*` tag, then verify that the release workflow completed successfully and that both the image and OCI chart are available before using them. Do not publish either artifact manually or assume that a tag alone proves publication succeeded.

## Configure the Google Web client

1. In Google Cloud Console, create an OAuth 2.0 Client ID with application type **Web application**.
2. Add the exact HTTPS value of `redirectURI` to **Authorized redirect URIs**. The path must be `/oauth/callback`; do not add a query or fragment.
3. Configure the consent screen and grant only the scopes required by your application.
4. Store the client ID and secret in a Kubernetes Secret or a secret manager. Prefer `googleOAuth.existingSecret` instead of committing a client secret in values.

The client ID and secret are mounted read-only as files. They are never passed as environment variable values. The mutable OAuth tokens are held separately in `tokenSecret.name`.

## Runtime state Secret

The chart does not render the runtime state Secret. Before serving HTTP traffic, the broker reads the Deployment named by `BROKER_DEPLOYMENT_NAME` in its Pod namespace. If `tokenSecret.name` is absent, the broker creates an empty Opaque Secret owned by that Deployment's UID. The Secret has no Argo CD tracking metadata and is not a Helm resource.

An existing state Secret is accepted only when it is mutable, Opaque, not being deleted, has exactly one matching Deployment owner reference, and has no Argo CD tracking ID, installation ID, or `app.kubernetes.io/instance` label. The broker does not adopt or rewrite an existing Secret. Upgrades from versions that used an externally created Secret therefore require an operator to verify and set the owner reference and remove tracking metadata without changing `data` before starting the new version. A mismatch stops startup rather than risking another Deployment's or Argo CD's state.

Ordinary container restarts, Pod replacement, rollouts, and scaling the Deployment to zero and back preserve the Secret UID and its OAuth state. Keep the Deployment's name and namespace stable and update it in place; a replacement Deployment has a new UID and cannot use the old Secret until an operator resolves that ownership conflict. Do not use a delete-and-recreate or Force/Replace rollout for the Deployment. Deleting the Deployment with Kubernetes' normal cascading deletion also deletes the owned Secret through garbage collection; the next Deployment starts with empty state and Google authorization must be completed again. An orphaned Secret with no owner is not adopted automatically.

The broker ServiceAccount can `get` and `update` only the named state Secret, `get` only the named Deployment, and `create` Secrets in the namespace. Kubernetes RBAC cannot restrict top-level `create` by `resourceNames`, so the `create` permission is namespace-wide. It does not grant access to other Secrets or permission to patch or delete Secrets.

The broker stores `token.json` and `pending.json` in this Secret:

- `token.json` contains `access_token`, `refresh_token`, `token_type`, `expires_at` (Unix seconds), and `scopes`.
- `pending.json` contains the short-lived authorization `state`, PKCE `code_verifier`, and `created_at` (Unix seconds).

These values are application-managed. Do not commit, paste, or manually construct their contents. The runtime state Secret is distinct from the client credential Secret mounted read-only by the Deployment.

## Install

The examples below use the existing-Secret mode and fictional values. Replace paths and values for your deployment; do not put real client credentials in a Git-managed values file.

```yaml
googleOAuth:
  existingSecret:
    name: oauth-client-example
    clientIdKey: clientId
    clientSecretKey: clientSecret

tokenSecret:
  name: broker-state-example

redirectURI: https://oauth.example.test/oauth/callback
scopes:
  - https://www.googleapis.com/auth/calendar.readonly

ingress:
  enabled: true
  className: example-ingress
  hosts:
    - oauth.example.test
  tls:
    - hosts:
        - oauth.example.test
      secretName: oauth-example-test-tls

networkPolicy:
  enabled: true
  internal:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: client-namespace
    podSelector:
      matchLabels:
        app.kubernetes.io/name: trusted-client
  callback:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: callback-namespace
    podSelector:
      matchLabels:
        app.kubernetes.io/name: ingress-controller
  dns:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: kube-system
    podSelector:
      matchLabels:
        k8s-app: kube-dns
  apiServerCIDRs:
    - 192.0.2.10/32
```

The host, selectors, and API-server CIDR above are fictional examples; replace them with values that match the pods and control-plane endpoint reachable in your cluster. Enable ingress only when the host, TLS Secret, and controller are configured.

The referenced client Secret must contain the configured keys, defaulting to `clientId` and `clientSecret`:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: oauth-client-example
  namespace: oauth-broker-example
type: Opaque
stringData:
  clientId: <OAuth-client-id>
  clientSecret: <OAuth-client-secret>
```

Install from a local checkout:

```sh
helm upgrade --install broker ./charts/k8s-google-oauth-broker \
  --namespace oauth-broker-example --create-namespace \
  --values values.yaml
```

Set an image `tag` or immutable `digest` that has actually been published before installing. When `image.digest` is non-empty, it takes precedence over `image.tag`.

## Client credential modes

Choose exactly one mode:

- **Existing Secret (recommended):** set `googleOAuth.existingSecret.name` and optionally `clientIdKey` / `clientSecretKey`. The chart does not generate a client credential Secret.
- **Direct values:** set both `googleOAuth.clientId` and `googleOAuth.clientSecret`; leave `existingSecret.name` empty. The chart generates a fixed `<release-fullname>-client` Secret with keys `clientId` and `clientSecret`.

Setting only one direct value, setting neither mode, or combining the two modes is rejected. The `tokenSecret.name` must also differ from the client credential Secret name. The direct Secret is not the mutable runtime token Secret.

**Warning:** Direct `googleOAuth.clientSecret` values are stored in Helm release data and can also be committed in a Git-managed values file. Use this mode only when that exposure is acceptable; the generated Secret does not remove the plaintext from Helm's stored release configuration. The chart prints a warning in `NOTES.txt` for direct mode without printing either credential.

## Network policy

The chart uses the standard NetworkPolicy mode by default and validates that each selector is non-empty before rendering. Each mode has separate namespace and pod selectors for the internal API source (TCP/8792) and callback ingress source (TCP/8794). Both selectors are combined with AND semantics. The callback Service and Ingress expose only port 8794 and `/oauth/callback`; port 8792 remains on a separate ClusterIP Service.

### Standard Kubernetes NetworkPolicy

The standard policy is enabled by default. Set its selectors and `apiServerCIDRs` as shown below; leave `networkPolicy.enabled: false` only when selecting Cilium mode.

```yaml
networkPolicy:
  enabled: true
  internal:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: client-namespace
    podSelector:
      matchLabels:
        app.kubernetes.io/name: trusted-client
  callback:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: callback-namespace
    podSelector:
      matchLabels:
        app.kubernetes.io/name: ingress-controller
  dns:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: kube-system
    podSelector:
      matchLabels:
        k8s-app: kube-dns
  apiServerCIDRs:
    - 192.0.2.10/32
```

This policy permits DNS to the selected DNS pods, TCP/443 egress to IPv4/IPv6 destinations, and TCP/443 or TCP/6443 to the configured API-server CIDRs. Standard Kubernetes NetworkPolicy cannot enforce FQDN destinations: the broad TCP/443 allowance is not a guarantee that only Google hosts are reachable. Set API-server CIDRs to the actual control-plane endpoint addresses reachable from broker pods.

### CiliumNetworkPolicy

For Cilium, set `cilium.enabled: true` and keep `networkPolicy.enabled: false`. Configure the same separate internal and callback source selector pairs. The Cilium policy adds DNS proxy rules, TCP/443 to `accounts.google.com` and `oauth2.googleapis.com`, and TCP/443 or TCP/6443 to the `kube-apiserver` entity. Namespace selector labels are translated to Cilium's namespace-label selectors; pod selectors remain Kubernetes pod-label selectors.

Do not enable both policy modes. The chart rejects that combination and never creates both allow policies simultaneously. When both modes are disabled, no network policy is rendered; enable and configure one mode to restrict access.

## Values reference

All values are defined in `charts/k8s-google-oauth-broker/values.yaml`; `values.schema.json` validates their types and security-sensitive combinations. `replicaCount` is fixed at `1` and `strategy` at `Recreate` because the broker serializes token state changes in one process.

| Value | Type / default | Purpose |
| --- | --- | --- |
| `nameOverride`, `fullnameOverride` | string / `""` | Override generated resource names. |
| `replicaCount` | integer / `1` (fixed) | Must remain one. |
| `strategy` | string / `Recreate` (fixed) | Prevent concurrent writers during replacement. |
| `image.repository` | string / `ghcr.io/akatukisora/k8s-google-oauth-broker` | Container image repository. |
| `image.tag` | string / `latest` | Image tag when no digest is set. |
| `image.digest` | string / `""` | Optional `sha256:<64 hex>` digest; takes precedence over tag. |
| `image.pullPolicy` | enum / `IfNotPresent` | Kubernetes image pull policy. |
| `resources.requests.cpu`, `resources.requests.memory` | `25m`, `64Mi` | Container resource requests. |
| `resources.limits.cpu`, `resources.limits.memory` | `250m`, `128Mi` | Container resource limits. |
| `podSecurityContext.runAsNonRoot`, `runAsUser`, `runAsGroup`, `fsGroup` | `true`, `65532`, `65532`, `65532` | Pod identity and mounted Secret group access. `runAsNonRoot` is fixed. |
| `podSecurityContext.fsGroupChangePolicy` | `OnRootMismatch` | Secret volume group ownership behavior. |
| `podSecurityContext.seccompProfile.type` | `RuntimeDefault` (fixed) | Pod seccomp profile. |
| `containerSecurityContext.allowPrivilegeEscalation` | `false` (fixed) | Prevent privilege escalation. |
| `containerSecurityContext.readOnlyRootFilesystem` | `true` (fixed) | Mount the container root filesystem read-only. |
| `containerSecurityContext.runAsNonRoot`, `runAsUser` | `true`, `65532` | Container identity. `runAsNonRoot` is fixed. |
| `containerSecurityContext.capabilities.drop` | `[ALL]` (required) | Drop all Linux capabilities; capability additions are rejected. |
| `containerSecurityContext.privileged` | `false` if set | Privileged mode is rejected. |
| `containerSecurityContext.seccompProfile.type` | `RuntimeDefault` if set | Container-level seccomp override, if supplied. |
| `serviceAccount.create` | boolean / `true` (fixed) | Create the chart's dedicated ServiceAccount. |
| `serviceAccount.name` | string / generated | Override the dedicated ServiceAccount name. |
| `serviceAccount.automountServiceAccountToken` | boolean / `true` (fixed) | Required for the broker's named Secret API access. |
| `serviceAccount.annotations` | string map / `{}` | ServiceAccount annotations. |
| `googleOAuth.clientId`, `googleOAuth.clientSecret` | string / empty | Direct mode; set both together. The secret value may be stored in Git and Helm release data. |
| `googleOAuth.existingSecret.name` | string / empty | Existing client credential Secret name; mutually exclusive with direct values. |
| `googleOAuth.existingSecret.clientIdKey` | string / `clientId` | Key containing the client ID. |
| `googleOAuth.existingSecret.clientSecretKey` | string / `clientSecret` | Key containing the client secret. |
| `tokenSecret.name` | string / required | Name of the runtime-state Secret created and validated by the broker; never rendered by the chart. |
| `redirectURI` | HTTPS URL / example callback | Exact Google Web-client redirect URI ending in `/oauth/callback`. |
| `scopes` | non-empty string array / `[]` | Required Google OAuth scopes. |
| `ingress.enabled` | boolean / `false` | Create an Ingress for the callback only. |
| `ingress.className` | string / `""` | Optional IngressClass name. |
| `ingress.annotations` | string map / `{}` | Controller-specific annotations. |
| `ingress.pathType` | enum / `Exact` | Path matching type. Use `Prefix` or `ImplementationSpecific` only if the controller does not support `Exact`. |
| `ingress.hosts` | string array / `[]` | Hosts for the fixed `/oauth/callback` route. Required when enabled. |
| `ingress.tls` | TLS array / `[]` | Kubernetes TLS host and Secret entries. |
| `networkPolicy.enabled` | boolean / `true` | Enable the standard NetworkPolicy mode. Requires internal, callback, DNS selectors and API-server CIDRs. |
| `networkPolicy.internal.namespaceSelector`, `podSelector` | label selectors | AND-combined source for TCP/8792. |
| `networkPolicy.callback.namespaceSelector`, `podSelector` | label selectors | AND-combined source for TCP/8794. |
| `networkPolicy.dns.namespaceSelector`, `podSelector` | label selectors | DNS pod destination for UDP/TCP 53. |
| `networkPolicy.apiServerCIDRs` | CIDR array / `[]` | API-server destination CIDRs allowed on TCP/443 and TCP/6443. |
| `cilium.enabled` | boolean / `false` | Enable CiliumNetworkPolicy instead of the standard policy. |
| `cilium.internal.namespaceSelector`, `podSelector` | label selectors | AND-combined source for TCP/8792. |
| `cilium.callback.namespaceSelector`, `podSelector` | label selectors | AND-combined source for TCP/8794. |
| `cilium.dns.namespaceSelector`, `podSelector` | label selectors | DNS endpoint selector used with DNS proxy rules. Defaults target kube-dns in `kube-system`. |

## Argo CD and mutable Secret data

The runtime state Secret is absent from Helm and Argo CD desired manifests. The broker creates it without Argo CD tracking metadata; Kubernetes `ownerReferences` identify the Deployment for garbage collection and do not make the Secret an Argo-managed desired resource. Argo CD may still display the Secret in a resource tree because it is a child of the tracked Deployment; visibility does not mean that Argo CD will render or directly prune it.

Do not add the runtime state Secret to an Argo CD source or add a tracking label or tracking annotation to it. Argo CD sync therefore does not write its `data` or directly prune the Secret. Kubernetes garbage collection can still delete it when the owning Deployment is deleted, regardless of Argo CD `Prune=false` or `Delete=false` settings that used to apply to a declaratively managed Secret.

Back up the mutable runtime state Secret because it contains OAuth refresh state. Do not add the fixed client credential Secret to that runtime-state backup set; source it from an external secret manager so it can be recreated separately.

## Operational boundaries

- The internal API has no application-level authentication. Restrict TCP/8792 to trusted client pods using one of the policy modes; do not expose the internal Service through an Ingress or LoadBalancer.
- The public listener accepts only the OAuth callback endpoint. An Ingress must route only `/oauth/callback` to the callback Service.
- The chart creates a dedicated ServiceAccount and namespaced Role. The broker can read and update only `tokenSecret.name`, create Secrets anywhere in the namespace, and read only the chart's Deployment; it cannot patch or delete Secrets or read the client credential Secret.
- The broker uses one replica with `Recreate`; it is not designed for active-active operation.
- The chart requires a configured runtime Secret name and a published container image. The broker creates the Secret at startup. The chart does not authorize Google consent, create TLS certificates, or provision an ingress controller.

## Validation

From the repository root, lint and render all three example modes:

```sh
for values in existing-secret-values.yaml direct-values.yaml cilium-values.yaml; do
  helm lint charts/k8s-google-oauth-broker -f "charts/k8s-google-oauth-broker/ci/$values"
  helm template broker charts/k8s-google-oauth-broker \
    --namespace oauth-broker-example \
    -f "charts/k8s-google-oauth-broker/ci/$values" \
    > "/tmp/oauth-broker-$values.yaml"
done

go run ./scripts/validate_chart_render.go --namespace oauth-broker-example \
  /tmp/oauth-broker-existing-secret-values.yaml \
  /tmp/oauth-broker-direct-values.yaml \
  /tmp/oauth-broker-cilium-values.yaml

kubeconform -summary -strict -ignore-missing-schemas \
  -schema-location default \
  -schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/3b743852b824013b4c6f16fbe7668882adb3e9af/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json' \
  /tmp/oauth-broker-existing-secret-values.yaml \
  /tmp/oauth-broker-direct-values.yaml \
  /tmp/oauth-broker-cilium-values.yaml
```

`-ignore-missing-schemas` can report a custom resource as skipped when its CRD schema is unavailable; skipped resources are not validated. Ensure the CiliumNetworkPolicy schema is available before treating the Cilium fixture as validated. These fixtures use reserved/example values and are not deployment credentials.
