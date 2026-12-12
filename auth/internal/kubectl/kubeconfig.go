// Package kubectl holds what kubectl reads from vks-terminal-auth: the kubeconfig that setup
// writes, and the ExecCredential that credential prints as kubectl's credential plugin.
package kubectl

import "github.com/b-team-hq/vks-terminal-vcfa/auth/internal/settings"

// NewConfig is the kubeconfig setup writes, with two contexts that act as the signed-in user:
//
//	portal:CLUSTER    the VKS cluster, checked against its CA (ca), through vks-terminal-auth
//	                  (self) as a credential plugin; the current context
//	portal:NAMESPACE  the vSphere Namespace's Kubernetes API through VCF Automation's proxy, with
//	                  the saved token (tokenFile), which kubectl reads each time (client-go programs
//	                  such as helm and k9s read it again every minute and after a 401)
//
// Without a cluster, it has only the second, as the current context.
func NewConfig(s *settings.Settings, ca []byte, self, tokenFile string) Config {
	k := Config{APIVersion: "v1", Kind: "Config"}
	clusterCtx, namespaceCtx := ContextNames(s)
	if clusterCtx != "" {
		plugin := &execConfig{APIVersion: credentialAPIVersion, Command: self, Args: []string{"credential"},
			InteractiveMode: "Never"}
		k.add(clusterCtx, cluster{Server: s.ClusterServer, CertificateAuthorityData: ca}, user{Exec: plugin}, "default")
	}
	k.add(namespaceCtx, cluster{Server: s.VCFAURL + s.NamespaceEndpoint}, user{TokenFile: tokenFile}, s.Namespace)
	return k
}

// ContextNames are the kubectl contexts for the cluster (empty without one) and the vSphere
// Namespace; the latter gets ":namespace" if both have the same name.
func ContextNames(s *settings.Settings) (cluster, namespace string) {
	namespace = "portal:" + s.Namespace
	if s.HasCluster() {
		cluster = "portal:" + s.Cluster
		if cluster == namespace {
			namespace += ":namespace"
		}
	}
	return cluster, namespace
}

// Config is a kubeconfig, as much of it as setup writes (kubectl reads JSON as well as YAML).
type Config struct {
	APIVersion     string         `json:"apiVersion"`
	Kind           string         `json:"kind"`
	Clusters       []namedCluster `json:"clusters"`
	Users          []namedUser    `json:"users"`
	Contexts       []namedContext `json:"contexts"`
	CurrentContext string         `json:"current-context"`
	Preferences    struct{}       `json:"preferences"`
}

// add adds a cluster, a user and a context, all called name; the first context added is current.
func (k *Config) add(name string, c cluster, u user, k8sNamespace string) {
	k.Clusters = append(k.Clusters, namedCluster{name, c})
	k.Users = append(k.Users, namedUser{name, u})
	k.Contexts = append(k.Contexts, namedContext{name, context{Cluster: name, User: name, Namespace: k8sNamespace}})
	if k.CurrentContext == "" {
		k.CurrentContext = name
	}
}

type namedCluster struct {
	Name    string  `json:"name"`
	Cluster cluster `json:"cluster"`
}

type cluster struct {
	Server                   string `json:"server"`
	CertificateAuthorityData []byte `json:"certificate-authority-data,omitempty"`
}

type namedUser struct {
	Name string `json:"name"`
	User user   `json:"user"`
}

// user is how kubectl authenticates: with a credential plugin or a token file.
type user struct {
	Exec      *execConfig `json:"exec,omitempty"`
	TokenFile string      `json:"tokenFile,omitempty"`
}

type execConfig struct {
	APIVersion      string   `json:"apiVersion"`
	Command         string   `json:"command"`
	Args            []string `json:"args"`
	InteractiveMode string   `json:"interactiveMode"`
}

type namedContext struct {
	Name    string  `json:"name"`
	Context context `json:"context"`
}

type context struct {
	Cluster   string `json:"cluster"`
	User      string `json:"user"`
	Namespace string `json:"namespace"`
}
