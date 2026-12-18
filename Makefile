# ENVTEST_K8S_VERSION refers to the version of kubebuilder assets to be downloaded by envtest binary.
ENVTEST_K8S_VERSION ?= 1.36.2

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

BUILD_TIME=$(date -u +"%Y-%m-%dT%H:%M:%SZ")

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

# Limit the scope of generation otherwise it will try to generate configs for non-controller code
GENPATH = "./api/v1;./api/v1alpha1;./internal/webhook/..."

CHART_PATH									= helm
CHART_OPERATOR_PATH							= $(CHART_PATH)/soperator
CHART_SOPERATORCHECKS_PATH					= $(CHART_PATH)/soperatorchecks
CHART_NODECONFIGURATOR_PATH					= $(CHART_PATH)/nodeconfigurator
CHART_OPERATOR_CRDS_PATH					= $(CHART_PATH)/soperator-crds
CHART_CLUSTER_PATH							= $(CHART_PATH)/slurm-cluster
CHART_STORAGE_PATH							= $(CHART_PATH)/slurm-cluster-storage
CHART_FLUXCD_PATH							= $(CHART_PATH)/soperator-fluxcd
CHART_ACTIVECHECK_PATH						= $(CHART_PATH)/soperator-activechecks
CHART_DCGM_EXPORTER_PATH					= $(CHART_PATH)/soperator-dcgm-exporter
CHART_SOPERATOR_NOTIFIER_PATH				= $(CHART_PATH)/soperator-notifier
CHART_NFS_SERVER_PATH						= $(CHART_PATH)/nfs-server
CHART_NODESETS_PATH							= $(CHART_PATH)/nodesets
CHART_SOPERATOR_MONITORING_DASHBOARDS_PATH	= $(CHART_PATH)/soperator-monitoring-dashboards
CHART_CUSTOM_CONFIGMAPS_PATH				= $(CHART_PATH)/soperator-custom-configmaps
CHART_FLUXCD_BOOTSTRAP_PATH					= $(CHART_PATH)/soperator-fluxcd-bootstrap
CHART_STORAGECLASSES						= $(CHART_PATH)/storageclasses
CHART_BACKUP_CONFIG							= $(CHART_PATH)/soperator-backup-config

NFS_VERSION	= $(NFS_VERSION_BASE)
VERSION		= $(VERSION_BASE)

IMAGE_VERSION			= $(VERSION)-slurm$(SLURM_VERSION)
IMAGE_TAG_SUFFIX		=
JAIL_IMAGE_VERSION		= $(VERSION_BASE)-slurm$(SLURM_VERSION)-cuda$(CUDA_VERSION)$(IMAGE_TAG_SUFFIX)
GO_CONST_VERSION_FILE	= internal/consts/version.go
# The file name has no unstable suffix: the release workflow reads the file of the released version.
RELEASE_NOTES_FILE		= release-notes/$(VERSION_BASE).md
IMAGE_REPO				= $(NEBIUS_REPO)

# For version sync test
VALUES_VERSION		= $(shell $(YQ) '.images.slurmctld' helm/slurm-cluster/values.yaml | awk -F':' '{print $$2}' | awk -F'-' '{print $$1}')
NFS_CHART_VERSION	= $(shell $(YQ) '.version' helm/nfs-server/Chart.yaml)
NFS_IMAGE_TAG		= $(shell $(YQ) '.image.tag' helm/nfs-server/values.yaml)


OPERATOR_IMAGE_TAG  = $(VERSION)

ifeq ($(shell uname), Darwin)
    SED_COMMAND = sed -i '' -e
else
    SED_COMMAND = sed -i -e
endif

ifeq ($(UNSTABLE), true)
    # "r" prefix ensures SHORT_SHA is alphanumeric, not purely numeric.
    # SemVer forbids leading zeros in numeric pre-release identifiers (e.g., "1.0.0-01234" is invalid).
    # CI sets BUILD_SHA to the PR head commit, because its checkout is a temporary merge commit.
    ifneq ($(BUILD_SHA),)
        SHORT_SHA		= r$(shell printf '%.8s' '$(BUILD_SHA)')
    else
        SHORT_SHA		= r$(shell git rev-parse --short=8 HEAD)
    endif
    VERSION				= $(VERSION_BASE)-$(SHORT_SHA)
    OPERATOR_IMAGE_TAG	= $(VERSION_BASE)-$(SHORT_SHA)
    IMAGE_VERSION		= $(VERSION_BASE)-slurm$(SLURM_VERSION)-$(SHORT_SHA)
    IMAGE_TAG_SUFFIX	= -$(SHORT_SHA)
    NFS_VERSION			= $(NFS_VERSION_BASE)-$(SHORT_SHA)
    IMAGE_REPO			= $(UNSTABLE_NEBIUS_REPO)
endif

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk command is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	$(CONTROLLER_GEN) crd webhook paths=$(GENPATH) output:crd:artifacts:config=config/crd/bases
	$(CONTROLLER_GEN) rbac:roleName=nodeconfigurator-role paths="./internal/rebooter/..." output:artifacts:config=config/rbac/nodeconfigurator/
	$(CONTROLLER_GEN) rbac:roleName=manager-role paths="./internal/controller/clustercontroller/...;  ./internal/controller/topologyconfcontroller/...; ./internal/controller/nodeconfigurator/...; ./internal/controller/nodesetcontroller/...; ./internal/controller/updatecontroller/..." output:artifacts:config=config/rbac/clustercontroller/
	$(CONTROLLER_GEN) rbac:roleName=soperator-checks-role paths="./internal/controller/soperatorchecks/..." output:artifacts:config=config/rbac/soperatorchecks/
.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	$(CONTROLLER_GEN) object paths=$(GENPATH)

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: manifests generate fmt vet envtest ## Run tests.
	KUBEBUILDER_ASSETS="$$($(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)"; \
	export KUBEBUILDER_ASSETS; \
	go test ./...

.PHONY: test-python
test-python: ## Run all Python unit tests, each test file from its own directory.
	@rc=0; \
	while IFS= read -r -d '' test_file; do \
		echo "Running $$test_file"; \
		PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover \
			-s "$$(dirname "$$test_file")" -p "$$(basename "$$test_file")" -v || rc=1; \
	done < <(find . -path ./.git -prune -o -path ./e2e -prune -o \
		-type f \( -name '*_test.py' -o -name 'test_*.py' \) -print0); \
	exit $$rc

.PHONY: test-coverage
test-coverage: manifests generate fmt vet envtest ## Run tests and generate test coverage.
	KUBEBUILDER_ASSETS="$$($(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)"; \
	export KUBEBUILDER_ASSETS; \
	go test ./... -coverprofile cover.out

.PHONY: lint
lint: golangci-lint ## Run golangci-lint linter & yamllint
	$(GOLANGCI_LINT) run

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	$(GOLANGCI_LINT) run --fix

.PHONY: helm
helm: generate manifests kustomize helmify ## Update soperator Helm chart
	$(KUSTOMIZE) build config/crd/bases > $(CHART_OPERATOR_PATH)/crds/slurmcluster-crd.yaml
	$(KUSTOMIZE) build config/crd/bases > $(CHART_OPERATOR_CRDS_PATH)/templates/slurmcluster-crd.yaml
# Because of helmify rewrite a file we need to make backup of values.yaml
	mv $(CHART_OPERATOR_PATH)/values.yaml $(CHART_OPERATOR_PATH)/values.yaml.bak
	mv $(CHART_NODECONFIGURATOR_PATH)/values.yaml $(CHART_NODECONFIGURATOR_PATH)/values.yaml.bak
	mv $(CHART_SOPERATORCHECKS_PATH)/values.yaml $(CHART_SOPERATORCHECKS_PATH)/values.yaml.bak
	$(KUSTOMIZE)  build --load-restrictor LoadRestrictionsNone config/rbac/clustercontroller  | $(HELMIFY) $(CHART_OPERATOR_PATH)
	$(KUSTOMIZE)  build --load-restrictor LoadRestrictionsNone config/rbac/nodeconfigurator  | $(HELMIFY) $(CHART_NODECONFIGURATOR_PATH)
	$(KUSTOMIZE)  build --load-restrictor LoadRestrictionsNone config/rbac/soperatorchecks  | $(HELMIFY) $(CHART_SOPERATORCHECKS_PATH)
	$(KUSTOMIZE)  build --load-restrictor LoadRestrictionsNone config/webhook | $(HELMIFY) $(CHART_OPERATOR_PATH)
	mv $(CHART_OPERATOR_PATH)/values.yaml.bak $(CHART_OPERATOR_PATH)/values.yaml
	mv $(CHART_NODECONFIGURATOR_PATH)/values.yaml.bak $(CHART_NODECONFIGURATOR_PATH)/values.yaml
	mv $(CHART_SOPERATORCHECKS_PATH)/values.yaml.bak $(CHART_SOPERATORCHECKS_PATH)/values.yaml
# Because of helmify rewrite a file we need to add the missing if statement
	@$(SED_COMMAND) '1s|^|{{- if and .Values.rebooter.generateRBAC .Values.rebooter.enabled }}\n|' $(CHART_NODECONFIGURATOR_PATH)/templates/nodeconfigurator-rbac.yaml
	@echo -e "\n{{- end }}" >> $(CHART_NODECONFIGURATOR_PATH)/templates/nodeconfigurator-rbac.yaml
# Add cert-manager annotations to webhook configurations and fix their order
	@if [ -f "$(CHART_OPERATOR_PATH)/templates/mutating-webhook-configuration.yaml" ]; then \
		awk 'BEGIN {in_metadata=0; done=0} \
		/^metadata:$$/ {print; in_metadata=1; next} \
		in_metadata && /^  name:/ {print; if (!done) {print "  {{- if .Values.certManager.enabled }}"; print "  annotations:"; print "    cert-manager.io/inject-ca-from: {{ .Release.Namespace }}/{{ include \"soperator.fullname\" . }}-serving-cert"; print "  {{- end }}"; done=1}; next} \
		in_metadata && /^  annotations:/ {next} \
		in_metadata && /^    cert-manager/ {next} \
		in_metadata && /^  \{\{- if .Values.certManager.enabled \}\}/ {next} \
		in_metadata && /^  \{\{- end \}\}/ {next} \
		in_metadata && /^  labels:/ {in_metadata=0} \
		{print}' \
		$(CHART_OPERATOR_PATH)/templates/mutating-webhook-configuration.yaml > $(CHART_OPERATOR_PATH)/templates/mutating-webhook-configuration.yaml.tmp && \
		mv $(CHART_OPERATOR_PATH)/templates/mutating-webhook-configuration.yaml.tmp $(CHART_OPERATOR_PATH)/templates/mutating-webhook-configuration.yaml; \
	fi
	@if [ -f "$(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml" ]; then \
		awk 'BEGIN {in_metadata=0; done=0} \
		/^metadata:$$/ {print; in_metadata=1; next} \
		in_metadata && /^  name:/ {print; if (!done) {print "  {{- if .Values.certManager.enabled }}"; print "  annotations:"; print "    cert-manager.io/inject-ca-from: {{ .Release.Namespace }}/{{ include \"soperator.fullname\" . }}-serving-cert"; print "  {{- end }}"; done=1}; next} \
		in_metadata && /^  annotations:/ {next} \
		in_metadata && /^    cert-manager/ {next} \
		in_metadata && /^  \{\{- if .Values.certManager.enabled \}\}/ {next} \
		in_metadata && /^  \{\{- end \}\}/ {next} \
		in_metadata && /^  labels:/ {in_metadata=0} \
		{print}' \
		$(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml > $(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml.tmp && \
		mv $(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml.tmp $(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml; \
	fi
# Add objectSelector to Secret webhook
	@if [ -f "$(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml" ]; then \
		awk '/name: vsecret-v1.kb.io/ {found=1} found && /^  rules:/ {print "  objectSelector:"; print "    matchLabels:"; print "      slurm.nebius.ai/webhook: \"true\""; found=0} {print}' \
		$(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml > $(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml.tmp && \
		mv $(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml.tmp $(CHART_OPERATOR_PATH)/templates/validating-webhook-configuration.yaml; \
	fi

.PHONY: get-version
get-version:
	@echo '$(VERSION)'

.PHONY: get-nfs-version
get-nfs-version:
	@echo '$(NFS_VERSION)'

.PHONY: get-slurm-version
get-slurm-version:
	@echo '$(SLURM_VERSION)'

.PHONY: get-operator-tag-version
get-operator-tag-version:
	@echo '$(OPERATOR_IMAGE_TAG)'

.PHONY: get-image-version
get-image-version:
	@echo '$(IMAGE_VERSION)'

.PHONY: get-jail-image-version
get-jail-image-version:
	@echo '$(JAIL_IMAGE_VERSION)'

jail_base_image = ((strenv(CUDA_VERSION) | select(length > 0)) // .defaults.cudaByUbuntu[strenv(UBUNTU_VERSION)]) as $$cuda \
	| select($$cuda | tag == "!!str" and length > 0) // error("missing default CUDA for Ubuntu \(strenv(UBUNTU_VERSION))") \
	| .baseImages.slurmTrainingDiag \
	| select(.repository | tag == "!!str" and length > 0) // error("missing jail base repository") \
	| .repository as $$repo \
	| [.variants[] | select(.slurm == strenv(JAIL_SLURM) and .ubuntu == strenv(UBUNTU_VERSION) and .cuda == $$cuda)] \
	| (select(length == 1) // error("expected one jail variant for Slurm \(strenv(JAIL_SLURM)), Ubuntu \(strenv(UBUNTU_VERSION)), CUDA \($$cuda), found \(length)")) \
	| .[0] | select(.tag | tag == "!!str" and length > 0) // error("missing jail base tag for Slurm \(.slurm), Ubuntu \(.ubuntu), CUDA \(.cuda)") \
	| "\($$repo):\(.tag)"

.PHONY: get-jail-base-image
get-jail-base-image: export JAIL_SLURM = $(SLURM_VERSION)
get-jail-base-image: yq ## Resolve the pinned base image for SLURM_VERSION, UBUNTU_VERSION and CUDA_VERSION.
	@"$(YQ)" -er '$(jail_base_image)' release.yaml

read_base_image = "$(YQ)" -er '.baseImages.$(1) \
	| select(.repository | tag == "!!str" and length > 0) // error("missing $(1) repository") \
	| .repository as $$repo \
	| [.variants[] | select(.ubuntu == strenv(UBUNTU_VERSION)$(2))] \
	| (select(length == 1) // error("expected one $(1) base for Ubuntu \(strenv(UBUNTU_VERSION))$(3), found \(length)")) \
	| (.[0].tag | select(tag == "!!str" and length > 0) // error("missing $(1) base tag")) \
	| "\($$repo):\(.)"' release.yaml

read_slurm_base = $(call read_base_image,slurm, and .slurm == strenv(SLURM_VERSION), and Slurm \(strenv(SLURM_VERSION)))
read_slurm_deb_version = "$(YQ)" -er '.versions.slurmDebBySlurm[strenv(SLURM_VERSION)] \
	| select(tag == "!!str" and length > 0) // error("missing Debian package version for Slurm \(strenv(SLURM_VERSION))")' release.yaml
read_stack_cuda = "$(YQ)" -er '[.baseImages.slurmTrainingDiag.variants[] \
	| select(.slurm == strenv(SLURM_VERSION) and .ubuntu == strenv(UBUNTU_VERSION))] \
	| (select(length == 1) // error("expected one CUDA version for Slurm \(strenv(SLURM_VERSION)), Ubuntu \(strenv(UBUNTU_VERSION)), found \(length)")) \
	| .[0].cuda' release.yaml
read_neubuntu_base = $(call read_base_image,neubuntu)
read_ansible_roles_base = $(call read_base_image,ansibleRoles)
read_munge_version = "$(YQ)" -er '.versions.libs.mungeByUbuntu[strenv(UBUNTU_VERSION)] \
	| select(tag == "!!str" and length > 0) // error("missing Munge package version for Ubuntu \(strenv(UBUNTU_VERSION))")' release.yaml
read_pyxis_version = "$(YQ)" -er '(.versions.libs.pyxis | map(select(. == strenv(PYXIS_VERSION))) | .[0]) \
	// error("unsupported Pyxis version \(strenv(PYXIS_VERSION))")' release.yaml

.PHONY: get-slurm-base-image get-neubuntu-base-image get-ansible-roles-base-image get-pyxis-version
get-slurm-base-image: yq
	@$(read_slurm_base)
get-neubuntu-base-image: yq
	@$(read_neubuntu_base)
get-ansible-roles-base-image: yq
	@$(read_ansible_roles_base)
get-pyxis-version: yq
	@$(read_pyxis_version)

validate_chart_defaults = . as $$r | (.versions.slurm | select(any_c(. == $$r.defaults.slurm)) // error("unsupported default Slurm: \($$r.defaults.slurm)")) \
	| ($$r.versions.ubuntu | select(any_c(. == $$r.defaults.ubuntu)) // error("unsupported default Ubuntu: \($$r.defaults.ubuntu)")) \
	| $$r.versions.ubuntu[] as $$os | $$r.defaults.cudaByUbuntu[$$os] as $$cuda \
	| ($$r.versions.cuda | select(any_c(. == $$cuda)) // error("unsupported default CUDA \($$cuda) for Ubuntu \($$os)")) \
	| [$$r.baseImages.slurmTrainingDiag.variants[] | select(.slurm == $$r.defaults.slurm and .ubuntu == $$os and .cuda == $$cuda)] \
	| select(length == 1) // error("expected one jail variant for Slurm \($$r.defaults.slurm), Ubuntu \($$os), CUDA \($$cuda)")

validate_slurm_versions = . as $$r | $$r.versions.slurm[] as $$slurm \
	| ($$r.versions.slurmDebBySlurm[$$slurm] | select(tag == "!!str" and length > 0) // error("missing Debian package version for Slurm \($$slurm)")) \
	| ([ $$r.baseImages.slurm.variants[] | select(.slurm == $$slurm and .ubuntu == $$r.defaults.ubuntu) ] | select(length == 1) // error("expected one default-Ubuntu build for Slurm \($$slurm)")) \
	| ([ $$r.baseImages.slurmTrainingDiag.variants[] | select(.slurm == $$slurm and .ubuntu == $$r.defaults.ubuntu) ] | select(length == 1) // error("expected one CUDA version for Slurm \($$slurm)"))

validate_nccl_versions = .versions as $$v | $$v.cuda[] as $$cuda | $$v.libs.ncclTestsByCuda[$$cuda] \
	| select(tag == "!!str" and length > 0) // error("missing NCCL tests version for CUDA \($$cuda)")

build_variants = .versions as $$v | .baseImages.$(1).variants[] | . as $$row \
	| select(($$v.slurm | any_c(. == $$row.slurm)) and ($$v.ubuntu | any_c(. == $$row.ubuntu))) \
	// error("unsupported $(1) base for Slurm \($$row.slurm), Ubuntu \($$row.ubuntu)")
slurm_builds = $(call build_variants,slurm) | [.slurm, .ubuntu] | @tsv
jail_builds = $(call build_variants,slurmTrainingDiag) \
	| select($$v.cuda | any_c(. == $$row.cuda)) // error("unsupported jail CUDA \($$row.cuda) for Slurm \($$row.slurm), Ubuntu \($$row.ubuntu)") \
	| [.slurm, .ubuntu, .cuda] | @tsv

.PHONY: validate-release
validate-release: yq ## Check the defaults and pinned inputs for every declared build variant.
	@$(YQ) -e '$(validate_chart_defaults)' release.yaml >/dev/null
	@$(YQ) -e '$(validate_slurm_versions)' release.yaml >/dev/null
	@set -e; $(YQ) -r '.versions.ubuntu[]' release.yaml | while read -r UBUNTU_VERSION; do \
		$(read_neubuntu_base) >/dev/null; \
		$(read_ansible_roles_base) >/dev/null; \
		$(read_munge_version) >/dev/null; \
	done
	@$(YQ) -e '$(validate_nccl_versions)' release.yaml >/dev/null
	@set -e; $(YQ) -er '$(slurm_builds)' release.yaml | \
	while read -r SLURM_VERSION UBUNTU_VERSION; do \
		$(read_slurm_base) >/dev/null; \
	done
	@set -e; $(YQ) -er '$(jail_builds)' release.yaml | \
	while read -r SLURM_VERSION UBUNTU_VERSION CUDA_VERSION; do \
		$(read_slurm_base) >/dev/null; \
		JAIL_SLURM="$$SLURM_VERSION" CUDA_VERSION="$$CUDA_VERSION" $(YQ) -er '$(jail_base_image)' release.yaml >/dev/null; \
	done

.PHONY: sync-version
sync-version: validate-release ## Sync versions from file
	@echo 'Version is - $(VERSION)'
	@echo 'Image version is - $(IMAGE_VERSION)'
	@echo 'Operator image tag is - $(OPERATOR_IMAGE_TAG)'
	@# region config/manager/kustomization.yaml
	@echo 'Syncing config/manager/kustomization.yaml'
	@$(YQ) -i ".images.[0].newName = \"$(IMAGE_REPO)/slurm-operator\"" "config/manager/kustomization.yaml"
	@$(YQ) -i ".images.[0].newTag = \"$(OPERATOR_IMAGE_TAG)\"" "config/manager/kustomization.yaml"
	@# endregion config/manager/kustomization.yaml

	@echo 'Syncing config/soperatorchecks/kustomization.yaml'
	@$(YQ) -i ".images.[0].newName = \"$(IMAGE_REPO)/soperatorchecks\"" "config/soperatorchecks/kustomization.yaml"
	@$(YQ) -i ".images.[0].newTag = \"$(OPERATOR_IMAGE_TAG)\"" "config/soperatorchecks/kustomization.yaml"
	@# endregion config/soperatorchecks/kustomization.yaml

	@# region config/manager/manager.yaml
	@echo 'Syncing config/manager/manager.yaml'
	@$(SED_COMMAND) "s/image: controller:[^ ]*/image: controller:$(OPERATOR_IMAGE_TAG)/" config/manager/manager.yaml
	@# endregion config/manager/manager.yaml

	@# region helm chart versions
	@echo 'Syncing helm chart versions'
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_OPERATOR_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_OPERATOR_CRDS_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_CLUSTER_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_STORAGE_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_SOPERATORCHECKS_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_NODECONFIGURATOR_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_FLUXCD_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_ACTIVECHECK_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_DCGM_EXPORTER_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_SOPERATOR_NOTIFIER_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_NODESETS_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_SOPERATOR_MONITORING_DASHBOARDS_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_CUSTOM_CONFIGMAPS_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_FLUXCD_BOOTSTRAP_PATH)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_STORAGECLASSES)/Chart.yaml"
	@$(YQ) -i ".version = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_BACKUP_CONFIG)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_OPERATOR_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_OPERATOR_CRDS_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_CLUSTER_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_STORAGE_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_SOPERATORCHECKS_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_NODECONFIGURATOR_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_FLUXCD_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_ACTIVECHECK_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_DCGM_EXPORTER_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_SOPERATOR_NOTIFIER_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_NODESETS_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_SOPERATOR_MONITORING_DASHBOARDS_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_CUSTOM_CONFIGMAPS_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_FLUXCD_BOOTSTRAP_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_STORAGECLASSES)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(OPERATOR_IMAGE_TAG)\"" "$(CHART_BACKUP_CONFIG)/Chart.yaml"
	@$(YQ) -i ".version = \"$(NFS_VERSION)\"" "$(CHART_NFS_SERVER_PATH)/Chart.yaml"
	@$(YQ) -i ".appVersion = \"$(NFS_VERSION)\"" "$(CHART_NFS_SERVER_PATH)/Chart.yaml"
	@# endregion helm chart versions
#
	@# region helm/slurm-cluster/values.yaml
	@echo 'Syncing helm/slurm-cluster/values.yaml'
	@$(YQ) -i '.slurmVersion = "$(DEFAULT_SLURM_VERSION)" | .imageTagsBySlurmVersion = (load("release.yaml").versions.slurm | map({"key": ., "value": "$(VERSION_BASE)-slurm" + . + "$(IMAGE_TAG_SUFFIX)"}) | from_entries) | .populateJailTagsBySlurmVersion = (load("release.yaml").baseImages.slurmTrainingDiag.variants | group_by(.slurm) | map({"key": .[0].slurm, "value": (map({"key": .cuda, "value": "$(VERSION_BASE)-slurm" + .slurm + "-cuda" + .cuda + "$(IMAGE_TAG_SUFFIX)"}) | from_entries)}) | from_entries) | .cudaVersion = "$(DEFAULT_CUDA_VERSION)" | .cudaVersion style=""' helm/slurm-cluster/values.yaml
	@$(SED_COMMAND) 's/\(\$$cudaVersion := default "\)[^"]*\(" .Values.cudaVersion\)/\1$(DEFAULT_CUDA_VERSION)\2/' helm/slurm-cluster/templates/slurm-cluster-cr.yaml
	@$(YQ) -i '.images.slurmctld = "" | .images.slurmrestd = "" | .images.slurmdbd = "" | .images.slurmd = "" | .images.sshd = "" | .images.munge = ""' "helm/slurm-cluster/values.yaml"
	@$(YQ) -i ".images.populateJailRepository = \"$(IMAGE_REPO)/populate_jail\"" "helm/slurm-cluster/values.yaml"
	@$(YQ) -i '.images.populateJailTag = ""' "helm/slurm-cluster/values.yaml"
	@$(YQ) -i ".images.soperatorExporter = \"$(IMAGE_REPO)/soperator-exporter:$(IMAGE_VERSION)\"" "helm/slurm-cluster/values.yaml"
	@$(YQ) -i ".images.sConfigController = \"$(IMAGE_REPO)/sconfigcontroller:$(OPERATOR_IMAGE_TAG)\"" "helm/slurm-cluster/values.yaml"
	@$(YQ) -i ".images.mariaDB = \"docker-registry1.mariadb.com/library/mariadb:12.1.2\"" "helm/slurm-cluster/values.yaml"
	@# endregion helm/slurm-cluster/values.yaml

	@# region helm/nodesets/values.yaml
	@echo 'Syncing helm/nodesets/values.yaml'
	@$(YQ) -i '.slurmVersion = "$(DEFAULT_SLURM_VERSION)" | .imageTagsBySlurmVersion = (load("release.yaml").versions.slurm | map({"key": ., "value": "$(VERSION_BASE)-slurm" + . + "$(IMAGE_TAG_SUFFIX)"}) | from_entries)' helm/nodesets/values.yaml
	@$(YQ) -i ".images.munge.repository = \"$(IMAGE_REPO)/munge\"" "helm/nodesets/values.yaml"
	@$(YQ) -i '.images.munge.tag = ""' "helm/nodesets/values.yaml"
	@$(YQ) -i ".images.slurmd.repository = \"$(IMAGE_REPO)/worker_slurmd\"" "helm/nodesets/values.yaml"
	@$(YQ) -i '.images.slurmd.tag = ""' "helm/nodesets/values.yaml"
	@$(YQ) -i '.nodesets[0].slurmd.image = null | .nodesets[0].munge.image = null' "helm/nodesets/values.yaml"
	@# endregion helm/nodesets/values.yaml

	@# region helm/soperator-activechecks/values.yaml
	@echo 'Syncing helm/soperator-activechecks/values.yaml'
	@$(YQ) -i '.slurmVersion = "$(DEFAULT_SLURM_VERSION)" | .imageTagsBySlurmVersion = (load("release.yaml").versions.slurm | map({"key": ., "value": "$(VERSION_BASE)-slurm" + . + "$(IMAGE_TAG_SUFFIX)"}) | from_entries) | .cudaVersion = "$(DEFAULT_CUDA_VERSION)" | .cudaVersion style="" | .ncclTestsVersions = load("release.yaml").versions.libs.ncclTestsByCuda' helm/soperator-activechecks/values.yaml
	@$(YQ) -i ".images.repository = \"$(IMAGE_REPO)\"" "helm/soperator-activechecks/values.yaml"
	@$(YQ) -i '.images.munge = "" | .images.k8sJob = "" | .images.sansible = "" | .images.slurmJob = ""' "helm/soperator-activechecks/values.yaml"
	@# endregion helm/soperator-activechecks/values.yaml

	@# region helm/nodeconfigurator/values.yaml
	@echo 'Syncing helm/nodeconfigurator/values.yaml'
	@$(YQ) -i ".rebooter.image.repository = \"$(IMAGE_REPO)/rebooter\"" "helm/nodeconfigurator/values.yaml"
	@$(YQ) -i ".rebooter.image.tag = \"$(OPERATOR_IMAGE_TAG)\"" "helm/nodeconfigurator/values.yaml"
	@# endregion helm/nodeconfigurator/values.yaml

	@# region helm/soperatorchecks/values.yaml
	@echo 'Syncing helm/soperatorchecks/values.yaml'
	@$(YQ) -i ".checks.manager.image.repository = \"$(IMAGE_REPO)/soperatorchecks\"" "helm/soperatorchecks/values.yaml"
	@$(YQ) -i ".checks.manager.image.tag = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperatorchecks/values.yaml"
	@# endregion helm/soperatorchecks/values.yaml

	@# region helm/nfs-server/values.yaml
	@echo 'Syncing helm/nfs-server/values.yaml'
	@$(YQ) -i ".image.repository = \"$(IMAGE_REPO)/nfs-server\"" "helm/nfs-server/values.yaml"
	@$(YQ) -i ".image.tag = \"$(NFS_VERSION)\"" "helm/nfs-server/values.yaml"
	@# endregion helm/nfs-server/values.yaml

	@# region helm/slurm-cluster/templates/_registry_helpers.tpl
	@echo "Syncing $(CHART_CLUSTER_PATH)/templates/_registry_helpers.tpl"
	@echo '{{/* This file is generated by make sync-version. */}}' >  $(CHART_CLUSTER_PATH)/templates/_registry_helpers.tpl
	@echo ''                                                       >>  $(CHART_CLUSTER_PATH)/templates/_registry_helpers.tpl
	@echo '{{/* Container registry with stable Docker images */}}' >> $(CHART_CLUSTER_PATH)/templates/_registry_helpers.tpl
	@echo '{{- define "slurm-cluster.containerRegistry" -}}'       >> $(CHART_CLUSTER_PATH)/templates/_registry_helpers.tpl
	@echo "    {{- \"$(IMAGE_REPO)\" -}}"           >> $(CHART_CLUSTER_PATH)/templates/_registry_helpers.tpl
	@echo "{{- end }}"                                             >> $(CHART_CLUSTER_PATH)/templates/_registry_helpers.tpl
	@# endregion helm/slurm-cluster/templates/_registry_helpers.tpl

	@# region helm/soperator/values.yaml
	@echo 'Syncing helm/soperator/values.yaml'
	@$(YQ) -i ".controllerManager.manager.image.repository = \"$(IMAGE_REPO)/slurm-operator\"" "helm/soperator/values.yaml"
	@$(YQ) -i ".controllerManager.manager.image.tag = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator/values.yaml"
	@# endregion helm/soperator/values.yaml

	@# region fluxcd/environment/nebius-cloud/*/bootstrap/flux-kustomization.yaml
	@echo 'Syncing helm/soperator-fluxcd/values.yaml'
	@$(YQ) -i ".spec.postBuild.substitute.soperator_version = \"$(OPERATOR_IMAGE_TAG)\"" "fluxcd/environment/nebius-cloud/dev/bootstrap/flux-kustomization.yaml"
	@$(YQ) -i ".spec.postBuild.substitute.soperator_version = \"$(OPERATOR_IMAGE_TAG)\"" "fluxcd/environment/nebius-cloud/prod/bootstrap/flux-kustomization.yaml"
	@# endregion fluxcd/environment/nebius-cloud/*/bootstrap/flux-kustomization.yaml

	@# region helm/soperator-fluxcd/values.yaml
	@echo 'Syncing helm/soperator-fluxcd/values.yaml'
	@$(YQ) -i ".helmRepository.nfsServer.url = \"oci://$(IMAGE_REPO)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".nfsServer.version = \"$(NFS_VERSION)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".slurmCluster.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".soperatorActiveChecks.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".soperator.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".nodesets.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".observability.dcgmExporter.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".notifier.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".storageClasses.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd/values.yaml"
	@$(YQ) -i ".customConfigmaps.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd/values.yaml"
	@# endregion helm/soperator-fluxcd/values.yaml

	@# region helm/soperator-fluxcd-bootstrap/values.yaml
	@echo 'Syncing helm/soperator-fluxcd-bootstrap/values.yaml'
	@$(YQ) -i ".helmRelease.chart.version = \"$(OPERATOR_IMAGE_TAG)\"" "helm/soperator-fluxcd-bootstrap/values.yaml"
	@# endregion helm/soperator-fluxcd-bootstrap/values.yaml

	@# region fluxcd/environment/local
	@echo 'Syncing fluxcd/environment/local/helmrelease.yaml'
	@$(YQ) -i ".spec.chart.spec.chart = \"helm-soperator-fluxcd\"" "fluxcd/environment/local/helmrelease.yaml"
	@$(YQ) -i ".spec.chart.spec.version = \"$(OPERATOR_IMAGE_TAG)\"" "fluxcd/environment/local/helmrelease.yaml"
	@echo 'Syncing fluxcd/environment/local/values.yaml'
	@$(YQ) -i ".soperator.version = \"$(OPERATOR_IMAGE_TAG)\"" "fluxcd/environment/local/values.yaml"
	@$(YQ) -i ".slurmCluster.version = \"$(OPERATOR_IMAGE_TAG)\"" "fluxcd/environment/local/values.yaml"
	@$(YQ) -i ".nfsServer.version = \"$(NFS_VERSION)\"" "fluxcd/environment/local/values.yaml"
	@$(YQ) -i ".nfsServer.overrideValues.image.tag = \"$(NFS_VERSION)\"" "fluxcd/environment/local/values.yaml"
	@echo 'Syncing fluxcd/environment/local/slurmCluster.yml'
	@$(YQ) -i ".slurmCluster.version = \"$(OPERATOR_IMAGE_TAG)\"" "fluxcd/environment/local/slurmCluster.yml"
	@# endregion fluxcd/environment/local

	@# region internal/consts
	@echo "Syncing $(GO_CONST_VERSION_FILE)"
	@echo '// This file is generated by make sync-version.' >  $(GO_CONST_VERSION_FILE)
	@echo 'package consts'                                  >> $(GO_CONST_VERSION_FILE)
	@echo ''                                                >> $(GO_CONST_VERSION_FILE)
	@echo 'const ('                                         >> $(GO_CONST_VERSION_FILE)
	@echo "	VersionCR = \"$(OPERATOR_IMAGE_TAG)\""          >> $(GO_CONST_VERSION_FILE)
	@echo ')'                                               >> $(GO_CONST_VERSION_FILE)
	@# endregion internal/consts

	@# region release-notes
	@if [ ! -f "$(RELEASE_NOTES_FILE)" ]; then \
		echo "Creating $(RELEASE_NOTES_FILE)"; \
		mkdir -p "$(dir $(RELEASE_NOTES_FILE))"; \
		echo '# Soperator $(patsubst %.0,%,$(VERSION_BASE)) release notes' > "$(RELEASE_NOTES_FILE)"; \
	fi
	@# endregion release-notes

.PHONY: sync-version-from-scratch
sync-version-from-scratch: generate manifests helm mock sync-version ## Regenerates all resources and syncs versions to them

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build manager binary with native toolchain.
	go build -o bin/manager cmd/main.go

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host with native toolchain.
	IS_PROMETHEUS_CRD_INSTALLED=true IS_MARIADB_CRD_INSTALLED=true ENABLE_WEBHOOKS=false go run cmd/main.go \
	 -log-level=debug -leader-elect=true -operator-namespace=soperator-system

.PHONY: docker-build-and-push
docker-build-and-push: ## Build and push docker images
ifndef IMAGE_NAME
	$(error IMAGE_NAME is not set)
endif
ifndef DOCKERFILE
	$(error DOCKERFILE is not set)
endif
ifndef UNSTABLE
	$(error UNSTABLE is not set)
endif
ifndef PLATFORM
	$(error PLATFORM is not set)
endif
ifndef ARCH
	$(error ARCH is not set)
endif

	@set -euo pipefail; \
	set --; \
	slurm_deb=$$($(read_slurm_deb_version)); \
	case "$(DOCKERFILE)" in \
		login/sshd.dockerfile|worker/slurmd.dockerfile|slurm_check_job/slurm_check_job.dockerfile) \
			pyxis=$$($(read_pyxis_version)); \
			slurm_base=$$($(read_slurm_base)); \
			cuda=$$($(read_stack_cuda)); \
			set -- --build-arg "PYXIS_VERSION=$$pyxis" --build-arg "SLURM_BASE_IMAGE=$$slurm_base" --build-arg "CUDA_VERSION=$$cuda"; \
			if [[ "$(DOCKERFILE)" != slurm_check_job/slurm_check_job.dockerfile ]]; then \
				pam_base=$$($(read_neubuntu_base)); \
				set -- "$$@" --build-arg "NEUBUNTU_BASE_IMAGE=$$pam_base"; \
			fi ;; \
		controller/slurmctld.dockerfile|accounting/slurmdbd.dockerfile|restd/slurmrestd.dockerfile) \
			base=$$($(read_slurm_base)); \
			set -- --build-arg "SLURM_BASE_IMAGE=$$base" ;; \
		munge/munge.dockerfile|k8s_check_job/k8s_check_job.dockerfile) \
			base=$$($(read_neubuntu_base)); \
			set -- --build-arg "NEUBUNTU_BASE_IMAGE=$$base"; \
			if [[ "$(DOCKERFILE)" == munge/munge.dockerfile ]]; then \
				munge=$$($(read_munge_version)); \
				set -- "$$@" --build-arg "MUNGE_DEB_VERSION=$$munge"; \
			fi ;; \
		sansible/sansible.dockerfile) \
			base=$$($(read_ansible_roles_base)); \
			set -- --build-arg "ANSIBLE_ROLES_BASE_IMAGE=$$base" ;; \
	esac; \
	if [ -n "$${CACHE_VERSION:-}" ]; then \
		CACHE_REF="$(IMAGE_REPO)/$(IMAGE_NAME):$${CACHE_VERSION}"; \
	else \
		CACHE_REF="$(IMAGE_REPO)/$(IMAGE_NAME):$(VERSION_BASE)-slurm$(SLURM_VERSION)-cache-$(ARCH)"; \
	fi; \
	docker buildx build \
		--platform $(PLATFORM) \
		--target $(IMAGE_NAME) \
		-t "$(IMAGE_REPO)/$(IMAGE_NAME):$(IMAGE_VERSION)-$(ARCH)" \
		-f images/$(DOCKERFILE) \
		--build-arg SLURM_VERSION="$(SLURM_VERSION)" \
		--build-arg SLURM_DEB_VERSION="$$slurm_deb" \
		--progress=plain \
		--push \
		--cache-from=type=registry,ref=$${CACHE_REF} \
		--cache-to=type=registry,ref=$${CACHE_REF},mode=max \
		$(DOCKER_BUILD_ARGS) \
		"$$@" \
		.

.PHONY: docker-create-manifest
docker-create-manifest: ## Create and push multi-arch manifest from per-arch tags
ifndef IMAGE_NAME
	$(error IMAGE_NAME is not set)
endif
ifndef IMAGE_VERSION
	$(error IMAGE_VERSION is not set)
endif
ifndef UNSTABLE
	$(error UNSTABLE is not set)
endif
	@set -euo pipefail; \
	ARCHES="$${ARCHES:-amd64 arm64}"; \
	NEBIUS_REPO="$(IMAGE_REPO)/$(IMAGE_NAME)"; \
	NEBIUS_MANIFEST="$$NEBIUS_REPO:$(IMAGE_VERSION)"; \
	\
	echo "Creating Nebius manifest: $$NEBIUS_MANIFEST"; \
	echo "Using arches: $$ARCHES"; \
	IMAGES=""; \
	for arch in $$ARCHES; do \
	  IMAGES="$$IMAGES $$NEBIUS_REPO:$(IMAGE_VERSION)-$$arch"; \
	done; \
	echo "Sources:$$IMAGES"; \
	docker buildx imagetools create -t "$$NEBIUS_MANIFEST" $$IMAGES; \
	if [ -n "$${REGISTRY_WARMING_FILE:-}" ]; then \
	  printf '%s\n' "$$NEBIUS_MANIFEST" >> "$$REGISTRY_WARMING_FILE" || echo "::warning::Cannot record image for warming"; \
	else \
	  .github/actions/warm-registry/warm_registry.sh "$$NEBIUS_MANIFEST" || echo "::warning::Registry warming failed"; \
	fi; \
	docker buildx imagetools inspect "$$NEBIUS_MANIFEST"; \
	\
	if [ "$(UNSTABLE)" = "false" ]; then \
	  if [ -z "$(GITHUB_REPO)" ]; then \
	    echo "WARN: GITHUB_REPO is empty, skipping GitHub manifest"; \
	  else \
	    GITHUB_REPO="$(GITHUB_REPO)/$(IMAGE_NAME)"; \
	    GITHUB_MANIFEST="$$GITHUB_REPO:$(IMAGE_VERSION)"; \
	    echo "Creating GitHub manifest: $$GITHUB_MANIFEST"; \
	    docker buildx imagetools create -t "$$GITHUB_MANIFEST" $$IMAGES; \
	    docker buildx imagetools inspect "$$GITHUB_MANIFEST"; \
	  fi; \
	fi

.PHONY: release-helm
release-helm: ## Build & push helm docker image
	mkdir -p "helm-releases"
	@echo "helm release to $(IMAGE_REPO)"
	./release_helm.sh -u "$(IMAGE_REPO)"
	rm -rf /helm-releases/*

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	$(KUSTOMIZE) build config/crd | $(KUBECTL) apply -f -

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	$(KUSTOMIZE) build config/crd | $(KUBECTL) delete --ignore-not-found=$(ignore-not-found) -f -

.PHONY: deploy
deploy: manifests kustomize ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	cd config/manager && $(KUSTOMIZE) edit set image controller=$(IMAGE_REPO)/slurm-operator:$(OPERATOR_IMAGE_TAG)
	$(KUSTOMIZE) build config/default | $(KUBECTL) apply -f -

.PHONY: deploy-flux
# Match the bootstrap chart: Flux waits for each child release independently of the parent.
deploy-flux: install-flux kustomize yq ## Deploy soperator via Flux CD to kind cluster (for local development)
	@test "$(FLUX_VERSION)" = "2.9.6" || { echo "Update config/flux image overrides before using another Flux version." >&2; exit 1; }
	@echo "Step 1: Installing Flux CD..."
	@echo "Checking cluster connectivity..."
	@if ! $(KUBECTL_CTX) cluster-info > /dev/null 2>&1; then \
		echo "❌ Cannot connect to cluster '$(KIND_CONTEXT)'. Please ensure the cluster is running."; \
		exit 1; \
	fi
	@echo "✅ Cluster is accessible"
	@$(KUBECTL_CTX) wait --for=condition=Ready nodes --all --timeout=2m
	@flux_work_dir="$$(mktemp -d)"; \
	trap 'rm -rf -- "$$flux_work_dir"' EXIT; \
	cp config/flux/kustomization.yaml "$$flux_work_dir/kustomization.yaml"; \
	$(FLUX) install --export > "$$flux_work_dir/install.yaml"; \
	if $(KUBECTL_CTX) get crd kustomizations.kustomize.toolkit.fluxcd.io >/dev/null 2>&1; then \
		$(FLUX) migrate --context $(KIND_CONTEXT); \
	fi; \
	$(KUBECTL_CTX) apply -k "$$flux_work_dir"; \
	$(KUBECTL_CTX) rollout status --namespace flux-system \
		deployment/source-controller deployment/kustomize-controller \
		deployment/helm-controller deployment/notification-controller --timeout=2m
	@echo ""
	@echo "Step 2: Determining OCI registry based on version..."
	@OCI_REPO="oci://$(IMAGE_REPO)"; \
	echo "Using OCI repository: $$OCI_REPO"; \
	echo ""; \
	echo "Step 3: Deploying Flux configuration for local environment..."; \
	$(KUSTOMIZE) build fluxcd/environment/local | \
		$(YQ) '(select(.kind == "HelmRelease" and .metadata.name == "soperator-fluxcd") | .spec) |= (.install.disableWait = true | .upgrade.disableWait = true)' - | \
		sed "s|url: oci://cr.nebius.cloud/soperator.*|url: $$OCI_REPO|g" | \
		$(KUBECTL_CTX) apply -f -; \
	echo ""; \
	echo "Step 4: Patching soperator-fluxcd-values ConfigMap with OCI repository..."; \
	$(KUBECTL_CTX) get configmap soperator-fluxcd-values -n flux-system -o yaml | \
		$(YQ) eval ".data.\"values.yaml\" |= (. | from_yaml | .helmRepository.soperator.url = \"$$OCI_REPO\" | to_yaml)" - | \
		$(KUBECTL_CTX) apply -f -; \
	echo ""; \
	ARCH=$$(uname -m); \
	if [ "$$ARCH" = "arm64" ] || [ "$$ARCH" = "aarch64" ]; then \
		echo "ARM architecture detected, applying ARM-specific patch..."; \
		$(KUBECTL_CTX) apply -f fluxcd/environment/local/arm-patch.yaml; \
	fi
	@echo ""
	@echo "✅ Flux deployment completed!"
	@echo ""
	@echo "To check status, run:"
	@echo "  kubectl --context $(KIND_CONTEXT) get helmreleases -n flux-system"
	@echo "  kubectl --context $(KIND_CONTEXT) get helmrepositories -n flux-system"
	@echo "  flux --context $(KIND_CONTEXT) get all -n flux-system"

.PHONY: undeploy
undeploy: ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	$(KUSTOMIZE) build config/default | $(KUBECTL) delete --ignore-not-found=$(ignore-not-found) -f -

.PHONY: undeploy-flux
undeploy-flux: install-flux kustomize ## Undeploy soperator from Flux CD
	@echo "Removing Flux configuration..."
	$(KUSTOMIZE) build fluxcd/environment/local | $(KUBECTL_CTX) delete --ignore-not-found=true -f -
	@echo "✅ Flux configuration removed"

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	@mkdir -p $(LOCALBIN)

## Tool Binaries
KUBECTL			?= kubectl
KUSTOMIZE		?= $(LOCALBIN)/kustomize
CONTROLLER_GEN	?= $(LOCALBIN)/controller-gen
ENVTEST			?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT	 = $(LOCALBIN)/golangci-lint
HELMIFY			?= $(LOCALBIN)/helmify
YQ				?= $(LOCALBIN)/yq
MOCKERY			?= $(LOCALBIN)/mockery
KIND			?= $(LOCALBIN)/kind
FLUX			?= $(LOCALBIN)/flux

## Tool Versions
KUSTOMIZE_VERSION			?= v5.8.1
CONTROLLER_TOOLS_VERSION	?= v0.21.0
ENVTEST_VERSION				?= v0.24.2-0.20260713111223-0f529e22d5c0
# Read by the GitHub CI workflow.
GOLANGCI_LINT_VERSION		?= v2.14.0
HELMIFY_VERSION				?= 0.4.20
HELM_VERSION				?= v3.22.0
HELM_UNITTEST_VERSION		?= 1.1.2
YQ_VERSION					?= 4.53.6
MOCKERY_VERSION				?= 2.53.8
KIND_VERSION				?= v0.33.0
FLUX_VERSION				?= 2.9.6

# Read the embedded module version: CLI version output can be unset by go install.
define install-go-tool
@current_version="$$(go version -m "$(1)" 2>/dev/null | awk '$$1 == "mod" {print $$3}' || true)"; \
if ! test -x "$(1)" || [ "$$current_version" != "$(3)" ]; then \
	echo "Installing $(notdir $(1)) $(3) (found: $${current_version:-none})"; \
	GOBIN="$(LOCALBIN)" GO111MODULE=on sh hack/retry-go.sh install "$(2)@$(3)"; \
fi
endef

.PHONY: kustomize
kustomize: | $(LOCALBIN) ## Download kustomize locally if necessary.
	$(call install-go-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

.PHONY: mockery
mockery: | $(LOCALBIN) ## Download mockery locally if necessary.
	$(call install-go-tool,$(MOCKERY),github.com/vektra/mockery/v2,v$(MOCKERY_VERSION))

.PHONY: mock
mock: mockery ## Generate mocks using mockery
	$(MOCKERY)

.PHONY: controller-gen
controller-gen: | $(LOCALBIN) ## Download controller-gen locally if necessary.
	$(call install-go-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen,$(CONTROLLER_TOOLS_VERSION))

.PHONY: envtest
envtest: | $(LOCALBIN) ## Download setup-envtest locally if necessary.
	test -s $(ENVTEST) && go version -m $(ENVTEST) | grep -q $(ENVTEST_VERSION) || \
	GOBIN="$(LOCALBIN)" sh hack/retry-go.sh install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(ENVTEST_VERSION)

.PHONY: golangci-lint
golangci-lint: | $(LOCALBIN) ## Download golangci-lint locally if necessary.
	@current_version="$$( $(GOLANGCI_LINT) version 2>/dev/null | awk '{print $$4}' || true)"; \
	if [ "$$current_version" != "$(patsubst v%,%,$(GOLANGCI_LINT_VERSION))" ]; then \
		echo "Installing golangci-lint $(GOLANGCI_LINT_VERSION) (found: $${current_version:-none})"; \
		curl -sSfL https://golangci-lint.run/install.sh | sh -s -- -b $(dir $(GOLANGCI_LINT)) $(GOLANGCI_LINT_VERSION); \
	fi

.PHONY: helmify
helmify: | $(LOCALBIN) ## Download helmify locally if necessary.
	$(call install-go-tool,$(HELMIFY),github.com/arttor/helmify/cmd/helmify,v$(HELMIFY_VERSION))

.PHONY: yq
yq: | $(LOCALBIN) ## Download yq locally if necessary.
	$(call install-go-tool,$(YQ),github.com/mikefarah/yq/v4,v$(YQ_VERSION)) >&2

# Make reloads this include after release.yaml or its field mapping changes.
release_fields = { \
    "VERSION_BASE": .versions.soperator, \
    "NFS_VERSION_BASE": .versions.nfsServer, \
    "SLURM_VERSION": .defaults.slurm, \
    "DEFAULT_SLURM_VERSION": .defaults.slurm, \
    "DEFAULT_CUDA_VERSION": (.defaults as $$d | $$d.cudaByUbuntu[$$d.ubuntu] // error("missing default CUDA for Ubuntu \($$d.ubuntu)")), \
    "DEFAULT_UBUNTU_VERSION": .defaults.ubuntu, \
    "DEFAULT_PYXIS_VERSION": .versions.libs.pyxis[0], \
    "GITHUB_REPO": .registries.stable.github, \
    "NEBIUS_REPO": .registries.stable.nebius, \
    "UNSTABLE_NEBIUS_REPO": .registries.unstable.nebius \
}

$(LOCALBIN)/release-config.mk: release.yaml $(firstword $(MAKEFILE_LIST)) | yq
	@tmp=$$(mktemp "$@.XXXXXX"); trap 'rm -f "$$tmp"' EXIT; \
	"$(YQ)" -e -o=props '$(release_fields) | select([.[] | (tag == "!!str" and test("^[A-Za-z0-9][A-Za-z0-9./_:+-]*$$"))] | all)' "$<" > "$$tmp" && \
	mv "$$tmp" "$@"

include $(LOCALBIN)/release-config.mk
UBUNTU_VERSION ?= $(DEFAULT_UBUNTU_VERSION)
PYXIS_VERSION ?= $(DEFAULT_PYXIS_VERSION)
export SLURM_VERSION UBUNTU_VERSION PYXIS_VERSION

.PHONY: install-kind
install-kind: | $(LOCALBIN) ## Download kind locally if necessary.
	@if test -x $(LOCALBIN)/kind && ! $(LOCALBIN)/kind version | grep -q $(KIND_VERSION); then \
		echo "$(LOCALBIN)/kind version is not expected $(KIND_VERSION). Removing it before installing."; \
		rm -rf $(LOCALBIN)/kind; \
	fi
	@if ! test -s $(LOCALBIN)/kind; then \
		echo "Installing kind $(KIND_VERSION)..."; \
		OS=$$(uname -s | tr '[:upper:]' '[:lower:]'); \
		ARCH=$$(uname -m); \
		if [ "$$ARCH" = "x86_64" ]; then ARCH="amd64"; fi; \
		if [ "$$ARCH" = "aarch64" ]; then ARCH="arm64"; fi; \
		curl -Lo $(LOCALBIN)/kind https://kind.sigs.k8s.io/dl/$(KIND_VERSION)/kind-$${OS}-$${ARCH}; \
		chmod +x $(LOCALBIN)/kind; \
	fi

.PHONY: install-flux
install-flux: | $(LOCALBIN) ## Download flux CLI locally if necessary.
	@if test -x $(LOCALBIN)/flux && ! $(LOCALBIN)/flux version --client | grep -q $(FLUX_VERSION); then \
		echo "$(LOCALBIN)/flux version is not expected $(FLUX_VERSION). Removing it before installing."; \
		rm -rf $(LOCALBIN)/flux; \
	fi
	@if ! test -s $(LOCALBIN)/flux; then \
		echo "Installing flux $(FLUX_VERSION)..."; \
		OS=$$(uname -s | tr '[:upper:]' '[:lower:]'); \
		ARCH=$$(uname -m); \
		if [ "$$ARCH" = "x86_64" ]; then ARCH="amd64"; fi; \
		if [ "$$ARCH" = "aarch64" ]; then ARCH="arm64"; fi; \
		curl -sL https://github.com/fluxcd/flux2/releases/download/v$(FLUX_VERSION)/flux_$(FLUX_VERSION)_$${OS}_$${ARCH}.tar.gz | tar xz -C $(LOCALBIN) flux; \
		chmod +x $(LOCALBIN)/flux; \
	fi

.PHONY: helmtest check-helm install-helm install-unittest

## helm unittest: Run helm unittest for all charts
helmtest: check-helm
	@echo "Running helm unittest"
	@helm unittest $(CHART_PATH)/*/

check-helm:
	@echo "Checking Helm installation..."
	@if ! command -v helm >/dev/null 2>&1; then \
		echo "Helm not found, installing..."; \
		$(MAKE) install-helm; \
	else \
		echo "Helm found: $$(helm version --short)"; \
	fi
	@echo "Checking helm-unittest plugin..."
	@if ! helm plugin list 2>/dev/null | grep -q unittest; then \
		echo "helm-unittest plugin not found, installing..."; \
		$(MAKE) install-unittest; \
	else \
		echo "helm-unittest plugin found"; \
	fi

install-helm:
	@echo "Installing Helm $(HELM_VERSION)..."
	@curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | DESIRED_VERSION=$(HELM_VERSION) bash

install-unittest:
	@echo "Installing helm-unittest plugin $(HELM_UNITTEST_VERSION)..."
	@helm plugin install https://github.com/helm-unittest/helm-unittest --version $(HELM_UNITTEST_VERSION)

##@ Kind Cluster

KIND_CLUSTER_NAME	?= soperator-dev
KIND_NODES			?= 2
KIND_K8S_VERSION	?= v1.36.4
KIND_CONTEXT		?= kind-$(KIND_CLUSTER_NAME)
# The soperator-fluxcd chart pins its control-plane workloads to the system nodeset, so every kind
# node carries the label - otherwise those pods stay Pending and their HelmReleases never go Ready.
KIND_NODESET_LABEL	?= slurm.nebius.ai/nodeset: system
KUBECTL_CTX			= $(KUBECTL) --context $(KIND_CONTEXT)

.PHONY: kind-create
kind-create: install-kind ## Create kind cluster with specified number of nodes
	@echo "Creating kind cluster '$(KIND_CLUSTER_NAME)' with $(KIND_NODES) nodes (Kubernetes $(KIND_K8S_VERSION))..."
	@if $(KIND) get clusters | grep -q "^$(KIND_CLUSTER_NAME)$$"; then \
		echo "Cluster '$(KIND_CLUSTER_NAME)' already exists"; \
		exit 1; \
	fi
	@echo "kind: Cluster" > /tmp/kind-config.yaml
	@echo "apiVersion: kind.x-k8s.io/v1alpha4" >> /tmp/kind-config.yaml
	@echo "nodes:" >> /tmp/kind-config.yaml
	@echo "- role: control-plane" >> /tmp/kind-config.yaml
	@echo "  labels:" >> /tmp/kind-config.yaml
	@echo "    $(KIND_NODESET_LABEL)" >> /tmp/kind-config.yaml
	@for i in $$(seq 1 $$(($(KIND_NODES) - 1))); do \
		echo "- role: worker" >> /tmp/kind-config.yaml; \
		echo "  labels:" >> /tmp/kind-config.yaml; \
		echo "    $(KIND_NODESET_LABEL)" >> /tmp/kind-config.yaml; \
	done
	@$(KIND) create cluster --name $(KIND_CLUSTER_NAME) --config /tmp/kind-config.yaml --image kindest/node:$(KIND_K8S_VERSION)
	@rm /tmp/kind-config.yaml
	@echo "✅ Kind cluster '$(KIND_CLUSTER_NAME)' created successfully with $(KIND_NODES) nodes"
	@echo "Switching kubectl context to kind-$(KIND_CLUSTER_NAME)..."
	@kubectl config use-context kind-$(KIND_CLUSTER_NAME)
	@echo "✅ kubectl context set to kind-$(KIND_CLUSTER_NAME)"

.PHONY: kind-delete
kind-delete: install-kind ## Delete kind cluster
	@echo "Deleting kind cluster '$(KIND_CLUSTER_NAME)'..."
	@$(KIND) delete cluster --name $(KIND_CLUSTER_NAME)
	@echo "✅ Kind cluster '$(KIND_CLUSTER_NAME)' deleted successfully"

.PHONY: kind-list
kind-list: install-kind ## List all kind clusters
	@$(KIND) get clusters

.PHONY: kind-load-images
kind-load-images: install-kind ## Load operator images into kind cluster
	@echo "Loading images into kind cluster '$(KIND_CLUSTER_NAME)'..."
	@if ! $(KIND) get clusters | grep -q "^$(KIND_CLUSTER_NAME)$$"; then \
		echo "Cluster '$(KIND_CLUSTER_NAME)' does not exist. Create it first with 'make kind-create'"; \
		exit 1; \
	fi
	@echo "Loading slurm-operator:$(OPERATOR_IMAGE_TAG)..."
	@$(KIND) load docker-image $(IMAGE_REPO)/slurm-operator:$(OPERATOR_IMAGE_TAG) --name $(KIND_CLUSTER_NAME) || true
	@echo "✅ Images loaded successfully"

.PHONY: kind-restart
kind-restart: kind-delete kind-create ## Restart kind cluster (delete and create)

.PHONY: kind-status
kind-status: ## Check kind cluster status
	@echo "Cluster: $(KIND_CLUSTER_NAME)"
	@echo "Context: $(KIND_CONTEXT)"
	@echo ""
	@echo "Nodes:"
	@$(KUBECTL_CTX) get nodes
	@echo ""
	@echo "Flux status:"
	@$(KUBECTL_CTX) get pods -n flux-system 2>/dev/null || echo "Flux not installed"
	@echo ""
	@echo "Soperator status:"
	@$(KUBECTL_CTX) get pods -n soperator-system 2>/dev/null || echo "Soperator not deployed"

.PHONY: jail-shell
jail-shell: ## Open interactive shell in jail environment via login pod
	@echo "Opening jail shell in login-0 pod..."
	@$(KUBECTL_CTX) exec -it -n soperator login-0 -- chroot /mnt/jail bash -l
