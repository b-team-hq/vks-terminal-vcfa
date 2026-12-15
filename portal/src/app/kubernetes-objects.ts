// The parts of the Kubernetes objects the page reads: from the CCI API (vSphere Namespaces and
// projects) and from each vSphere Namespace's Kubernetes API (clusters, ClusterAddons, pods,
// Secrets and ConfigMaps).

export interface Meta {
  name: string;
  namespace?: string;
  uid?: string;
  labels?: Record<string, string>;
  annotations?: Record<string, string>;
}
export interface List<T> {
  items?: T[];
}
export interface ProjectObject {
  metadata: Meta;
}
export interface SupervisorNamespaceObject {
  metadata: Meta;
  status?: { phase?: string; namespaceEndpointURL?: string };
}
export interface ClusterObject {
  metadata: Meta;
  spec?: { topology?: { version?: string } };
  status?: {
    phase?: string;
    controlPlaneReady?: boolean;
    initialization?: { controlPlaneInitialized?: boolean };
  };
}
export interface PodObject {
  metadata: Meta;
  spec?: {
    automountServiceAccountToken?: boolean;
    containers?: { name?: string; image?: string; command?: string[]; args?: string[] }[];
    initContainers?: unknown[];
    ephemeralContainers?: unknown[];
    volumes?: { name?: string; configMap?: { name?: string }; emptyDir?: object }[];
  };
  status?: {
    phase?: string;
    reason?: string;
    message?: string;
    conditions?: { type: string; status: string; reason?: string; message?: string }[];
    containerStatuses?: {
      imageID?: string;
      restartCount?: number;
      state?: {
        waiting?: { reason?: string; message?: string };
        terminated?: { reason?: string; exitCode?: number };
      };
    }[];
  };
}
/** A Secret or a ConfigMap: its data, by key (base64 in a Secret). */
export interface DataObject {
  data?: Record<string, string>;
}
/**
 * A cluster's ClusterAddon on the Supervisor (addons.kubernetes.vmware.com/v1alpha1): where VKS
 * reports whether an add-on has finished installing on the cluster.
 */
export interface ClusterAddonObject {
  metadata: Meta;
  status?: {
    conditions?: { type: string; status: string; reason?: string; message?: string }[];
    releaseRef?: { name?: string; namespace?: string };
  };
}
