package consts

const (
	AnnotationVersions = "versions"

	AnnotationDefaultContainerName = "kubectl.kubernetes.io/default-container"
	AnnotationClusterName          = K8sGroupNameSoperator + "/cluster"
	AnnotationActiveCheckName      = K8sGroupNameSoperator + "/activecheck"

	AnnotationParentalClusterRefName = K8sGroupNameSoperator + "/parental-cluster-ref"

	// Reconfigure keys of a ConfigMap that a JailedConfig places into the jail. Whoever owns the
	// content writes them in the same update as the content; sconfigcontroller reconfigures Slurm
	// when a key differs from the one it recorded at the last reconfigure: at once for the immediate
	// key, after the quiet window for the deferred one. A ConfigMap without keys is never a reason
	// to reconfigure.
	AnnotationReconfigureImmediateKey = K8sGroupNameSoperator + "/reconfigure-immediate-key"
	AnnotationReconfigureDeferredKey  = K8sGroupNameSoperator + "/reconfigure-deferred-key"
)
