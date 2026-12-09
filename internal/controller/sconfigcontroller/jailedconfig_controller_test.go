/*
Copyright 2025 Nebius B.V.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package sconfigcontroller

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	k8srest "k8s.io/client-go/rest"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"

	ctrl "sigs.k8s.io/controller-runtime"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v0044 "github.com/SlinkyProject/slurm-client/api/v0044"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/controller/sconfigcontroller/deferral"
	fakes "nebius.ai/slurm-operator/internal/controller/sconfigcontroller/fake"
	slurmapifake "nebius.ai/slurm-operator/internal/slurmapi/fake"
	"nebius.ai/slurm-operator/internal/utils/jailedpayload"
)

func newTestJailedConfigController(
	t *testing.T,
	configMap *corev1.ConfigMap,
	jailedConfig *slurmv1alpha1.JailedConfig,
	interceptorFuncs *interceptor.Funcs,
) (*JailedConfigReconciler, *slurmapifake.MockClient, *fakes.MockFs, *fakes.MockClock, error) {
	scheme := runtime.NewScheme()
	err := corev1.AddToScheme(scheme)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	err = slurmv1alpha1.AddToScheme(scheme)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	clientBuilder := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(jailedConfig).
		WithRuntimeObjects(
			configMap,
			jailedConfig,
		)
	if interceptorFuncs != nil {
		clientBuilder = clientBuilder.WithInterceptorFuncs(*interceptorFuncs)
	}
	fakeClient := clientBuilder.Build()

	mgr, err := ctrl.NewManager(&k8srest.Config{}, ctrl.Options{
		Scheme: scheme,
		NewClient: func(config *rest.Config, options client.Options) (client.Client, error) {
			return fakeClient, nil
		},
	})
	if err != nil {
		return nil, nil, nil, nil, err
	}

	clock := newTestClock(t, func() time.Time { return testStart })
	apiClient := slurmapifake.NewMockClient(t)
	fakeFs := fakes.NewMockFs(t)

	sctrl := NewJailedConfigReconciler(
		mgr.GetClient(),
		mgr.GetClient(),
		mgr.GetScheme(),
		"test-cluster",
		events.NewFakeRecorder(100),
		apiClient,
		fakeFs,
		1*time.Second, // Poll interval for tests
		1*time.Minute, // Wait timeout for tests
		testQuietWindow,
	)

	sctrl.clock = clock

	return sctrl, apiClient, fakeFs, clock, nil
}

const (
	testNamespace    = "soperator"
	testConfigMap    = "soperator-slurm-configs"
	testJailedConfig = "soperator-jailed-config"
)

var (
	testStart       = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	testQuietWindow = deferral.Policy{Cooldown: 15 * time.Minute, Debounce: time.Minute, DebounceCap: 5 * time.Minute}
)

// newTestClock is a clock mock whose Now is answered by now.
func newTestClock(t *testing.T, now func() time.Time) *fakes.MockClock {
	t.Helper()
	clock := fakes.NewMockClock(t)
	clock.On("Now").Return(now).Maybe()
	return clock
}

type testOptions struct {
	configMap        corev1.ConfigMap
	jailedConfig     slurmv1alpha1.JailedConfig
	interceptorFuncs *interceptor.Funcs
}

type testOption func(*testOptions)

func withConfigMapData(data map[string]string) testOption {
	return func(args *testOptions) {
		args.configMap.Data = data
	}
}

func withConfigMapBinaryData(data map[string][]byte) testOption {
	return func(args *testOptions) {
		args.configMap.BinaryData = data
	}
}

func withItems(items []corev1.KeyToPath) testOption {
	return func(args *testOptions) {
		args.jailedConfig.Spec.Items = items
	}
}

func withDefaultMode(defaultMode *int32) testOption {
	return func(args *testOptions) {
		args.jailedConfig.Spec.DefaultMode = defaultMode
	}
}

func withReconfigureKeys(keys jailedpayload.ReconfigureKeys) testOption {
	return func(args *testOptions) {
		keys.ApplyTo(&args.configMap)
	}
}

func withStatus(status slurmv1alpha1.JailedConfigStatus) testOption {
	return func(args *testOptions) {
		args.jailedConfig.Status = status
	}
}

func prepareTest(t *testing.T, options ...testOption) (*JailedConfigReconciler, ctrl.Request, *slurmapifake.MockClient, *fakes.MockFs, *fakes.MockClock) {
	opts := &testOptions{
		configMap: corev1.ConfigMap{
			TypeMeta: metav1.TypeMeta{
				Kind:       "ConfigMap",
				APIVersion: "v1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      testConfigMap,
				Namespace: testNamespace,
			},
		},
		jailedConfig: slurmv1alpha1.JailedConfig{
			TypeMeta: metav1.TypeMeta{
				Kind:       "JailedConfig",
				APIVersion: "slurm.nebius.ai/v1alpha1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      testJailedConfig,
				Namespace: testNamespace,
				Labels: map[string]string{
					consts.LabelInstanceKey: "test-cluster",
				},
			},
			Spec: slurmv1alpha1.JailedConfigSpec{
				ConfigMap: slurmv1alpha1.ConfigMapReference{
					Name: testConfigMap,
				},
			},
			Status: slurmv1alpha1.JailedConfigStatus{},
		},
	}

	for _, option := range options {
		option(opts)
	}

	request := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      testJailedConfig,
			Namespace: testNamespace,
		},
	}

	sctrl, apiClient, fakeFs, clock, err := newTestJailedConfigController(t, &opts.configMap, &opts.jailedConfig, opts.interceptorFuncs)
	require.NoError(t, err)

	return sctrl, request, apiClient, fakeFs, clock
}

// prepareFs expects one file to be replaced.
func prepareFs(
	fs *fakes.MockFs,
	dirName string,
	fileName string,
	content []byte,
	fileMode os.FileMode,
) {
	tempFileName := fileName + ".tmp"

	mock.InOrder(
		fs.
			On("MkdirAll", dirName, os.FileMode(0o755)).
			Return(nil),
		fs.
			On("PrepareNewFile", fileName, content, fileMode).
			Return(tempFileName, nil),
		fs.
			On("RenameExchange", tempFileName, fileName).
			Return(nil),
		fs.
			On("SyncCaches").
			Return(nil),
		fs.
			On("Remove", tempFileName).
			Return(nil),
	)
}

// prepareSlurmApi expects one reconfigure with every slurmd restarting after it, and returns the
// reconfigure call, so a test can act while the reconfigure runs.
func prepareSlurmApi(
	slurmapi *slurmapifake.MockClient,
	clock *fakes.MockClock,
) *mock.Call {
	nodeNames := []string{"node1", "node2", "node3"}
	slurmdStartTimeBefore := int64(1)
	slurmdStartTimeAfter := int64(2)

	var nodesBefore v0044.V0044Nodes
	for _, nodeName := range nodeNames {
		nodesBefore = append(nodesBefore, v0044.V0044Node{
			Name: &nodeName,
			SlurmdStartTime: &v0044.V0044Uint64NoValStruct{
				Infinite: ptr.To(false),
				Number:   &slurmdStartTimeBefore,
				Set:      ptr.To(true),
			},
			State: &[]v0044.V0044NodeState{v0044.V0044NodeStateALLOCATED},
		})
	}

	var nodesOneDone v0044.V0044Nodes
	for i, nodeName := range nodeNames {
		slurmdStartTime := slurmdStartTimeBefore
		if i == 0 {
			slurmdStartTime = slurmdStartTimeAfter
		}

		nodesOneDone = append(nodesOneDone, v0044.V0044Node{
			Name: &nodeName,
			SlurmdStartTime: &v0044.V0044Uint64NoValStruct{
				Infinite: ptr.To(false),
				Number:   &slurmdStartTime,
				Set:      ptr.To(true),
			},
			State: &[]v0044.V0044NodeState{v0044.V0044NodeStateALLOCATED},
		})
	}

	var nodesAfter v0044.V0044Nodes
	for _, nodeName := range nodeNames {
		nodesAfter = append(nodesAfter, v0044.V0044Node{
			Name: &nodeName,
			SlurmdStartTime: &v0044.V0044Uint64NoValStruct{
				Infinite: ptr.To(false),
				Number:   &slurmdStartTimeAfter,
				Set:      ptr.To(true),
			},
			State: &[]v0044.V0044NodeState{v0044.V0044NodeStateALLOCATED},
		})
	}

	mkNodes200Resp := func(nodes v0044.V0044Nodes) *v0044.SlurmV0044GetNodesResponse {
		return &v0044.SlurmV0044GetNodesResponse{
			HTTPResponse: &http.Response{
				StatusCode: http.StatusOK,
			},
			JSON200: &v0044.V0044OpenapiNodesResp{
				Errors: &[]v0044.V0044OpenapiError{},
				Nodes:  nodes,
			},
		}
	}

	nodesBeforeResp := mkNodes200Resp(nodesBefore)

	reconfigureResponse := &v0044.SlurmV0044GetReconfigureResponse{
		HTTPResponse: &http.Response{
			StatusCode: http.StatusOK,
		},
		JSON200: &v0044.V0044OpenapiResp{
			Errors: &[]v0044.V0044OpenapiError{},
		},
	}

	nodesOneDoneResp := mkNodes200Resp(nodesOneDone)
	nodesAfterResp := mkNodes200Resp(nodesAfter)

	mkTimeChan := func() <-chan time.Time {
		now := time.Now()
		res := make(chan time.Time, 1)
		res <- now
		close(res)
		return res
	}

	getNodesBefore := slurmapi.
		On("SlurmV0044GetNodesWithResponse", anyContext, emptyGetNodesParams).
		Return(nodesBeforeResp, nil).
		Once()
	reconfigure := slurmapi.
		On("SlurmV0044GetReconfigureWithResponse", anyContext).
		Return(reconfigureResponse, nil)
	mock.InOrder(
		getNodesBefore,
		reconfigure,
		slurmapi.
			On("SlurmV0044GetNodesWithResponse", anyContext, emptyGetNodesParams).
			Return(nodesBeforeResp, nil).
			Once(),
		clock.
			On("After", 1*time.Second).
			Return(mkTimeChan()).
			Once(),
		slurmapi.
			On("SlurmV0044GetNodesWithResponse", anyContext, emptyGetNodesParams).
			Return(nodesOneDoneResp, nil).
			Once(),
		clock.
			On("After", 1*time.Second).
			Return(mkTimeChan()).
			Once(),
		slurmapi.
			On("SlurmV0044GetNodesWithResponse", anyContext, emptyGetNodesParams).
			Return(nodesAfterResp, nil),
	)
	return reconfigure
}

var anyContext = mock.MatchedBy(func(val interface{}) bool {
	_, ok := val.(context.Context)
	return ok
})

var emptyGetNodesParams *v0044.SlurmV0044GetNodesParams = nil

func TestJailedConfigReconciler_Empty(t *testing.T) {
	sctrl, request, _, _, _ := prepareTest(t) //nolint:dogsled

	// Expect nothing to happen in fs and slurm API

	_, err := sctrl.Reconcile(context.Background(), request)
	require.NoError(t, err)

	jailedConfig := &slurmv1alpha1.JailedConfig{}
	require.NoError(t, sctrl.Client.Get(context.Background(), request.NamespacedName, jailedConfig))
	condition := meta.FindStatusCondition(jailedConfig.Status.Conditions, string(slurmv1alpha1.Reconfigured))
	require.NotNil(t, condition)
	require.Equal(t, metav1.ConditionTrue, condition.Status)
	require.Equal(t, slurmv1alpha1.ReasonNotRequested, condition.Reason)
	require.Nil(t, jailedConfig.Status.Reconfigured, "a ConfigMap without keys is never reconfigured for")
	require.Equal(t, jailedpayload.Hash(map[string]jailedpayload.File{}), jailedConfig.Status.AppliedHash)
}

func TestJailedConfigReconciler_SingleData(t *testing.T) {
	t.Parallel()

	dirName := "/etc"
	fileName := "/etc/config.txt"
	content := "config data"

	sctrl, request, _, fs, _ := prepareTest(
		t,
		withConfigMapData(map[string]string{
			fileName: content,
		}),
	)

	prepareFs(fs, dirName, fileName, []byte(content), os.FileMode(0o644))

	_, err := sctrl.Reconcile(context.Background(), request)
	require.NoError(t, err)
}

func TestJailedConfigReconciler_SingleBinaryData(t *testing.T) {
	t.Parallel()

	dirName := "/etc"
	fileName := "/etc/config.txt"
	content := []byte{1, 2, 3}

	sctrl, request, _, fs, _ := prepareTest(
		t,
		withConfigMapBinaryData(map[string][]byte{
			fileName: content,
		}),
	)

	prepareFs(fs, dirName, fileName, content, os.FileMode(0o644))

	_, err := sctrl.Reconcile(context.Background(), request)
	require.NoError(t, err)

}

func TestJailedConfigReconciler_Mode(t *testing.T) {
	t.Parallel()

	dirName := "/etc"

	type testFile struct {
		fileName     string
		mode         *int32
		expectedMode os.FileMode
	}

	testCases := []struct {
		name        string
		defaultMode *int32
		files       []testFile
	}{
		{
			name:        "single file, no modes",
			defaultMode: nil,
			files: []testFile{{
				fileName:     "a",
				mode:         nil,
				expectedMode: 0o644,
			}},
		},
		{
			name:        "single file, defaultMode",
			defaultMode: ptr.To(int32(0o700)),
			files: []testFile{{
				fileName:     "a",
				mode:         nil,
				expectedMode: 0o700,
			}},
		},
		{
			name:        "single file, mode",
			defaultMode: nil,
			files: []testFile{{
				fileName:     "a",
				mode:         ptr.To(int32(0o700)),
				expectedMode: 0o700,
			}},
		},
		{
			name:        "two files, all modes different",
			defaultMode: ptr.To(int32(0o755)),
			files: []testFile{
				{
					fileName:     "a",
					mode:         ptr.To(int32(0o750)),
					expectedMode: 0o750,
				},
				{
					fileName:     "b",
					mode:         ptr.To(int32(0o740)),
					expectedMode: 0o740,
				},
			},
		},
	}

	for _, tCase := range testCases {
		t.Run(tCase.name, func(t *testing.T) {
			t.Parallel()

			content := []byte{1, 2, 3}

			configMapData := map[string][]byte{}
			for _, file := range tCase.files {
				configMapData[file.fileName] = content
			}

			var items []corev1.KeyToPath
			for _, file := range tCase.files {
				items = append(items, corev1.KeyToPath{
					Key:  file.fileName,
					Path: dirName + "/" + file.fileName,
					Mode: file.mode,
				})
			}

			sctrl, request, _, fs, _ := prepareTest(
				t,
				withConfigMapBinaryData(configMapData),
				withItems(items),
				withDefaultMode(tCase.defaultMode),
			)

			for _, file := range tCase.files {
				fileName := dirName + "/" + file.fileName
				prepareFs(
					fs,
					dirName,
					fileName,
					content,
					file.expectedMode,
				)
			}

			_, err := sctrl.Reconcile(context.Background(), request)
			require.NoError(t, err)
		})
	}
}

func TestJailedConfigReconciler_Path(t *testing.T) {
	t.Parallel()

	// this dirname must match all dirnames of absolute path test cases
	dirName := "/etc"
	absoluteFileName := "/etc/config.txt"
	relativeFileName := "foo/bar/config.txt"
	plainFileName := "config.txt"

	testCases := []struct {
		name             string
		configMapKey     string
		jailedConfigPath *string
		error            bool
	}{
		{
			name:             "absolute path in ConfigMap, no KeyToPath",
			configMapKey:     absoluteFileName,
			jailedConfigPath: nil,
			error:            false,
		},
		{
			name:             "relative path in ConfigMap, no KeyToPath",
			configMapKey:     relativeFileName,
			jailedConfigPath: nil,
			error:            true,
		},
		{
			name:             "plain file name in ConfigMap, absolute KeyToPath",
			configMapKey:     plainFileName,
			jailedConfigPath: &absoluteFileName,
			error:            false,
		},
		{
			name:             "plain file name in ConfigMap, relative KeyToPath",
			configMapKey:     plainFileName,
			jailedConfigPath: &relativeFileName,
			error:            true,
		},
	}

	for _, tCase := range testCases {
		t.Run(tCase.name, func(t *testing.T) {
			t.Parallel()

			content := []byte{1, 2, 3}

			var items []corev1.KeyToPath
			if tCase.jailedConfigPath != nil {
				items = append(items, corev1.KeyToPath{
					Key:  tCase.configMapKey,
					Path: *tCase.jailedConfigPath,
				})
			}

			sctrl, request, _, fs, _ := prepareTest(
				t,
				withConfigMapBinaryData(map[string][]byte{
					tCase.configMapKey: content,
				}),
				withItems(items),
			)

			if tCase.error {
				_, err := sctrl.Reconcile(context.Background(), request)
				require.ErrorContains(t, err, "must be absolute")
			} else {
				prepareFs(fs, dirName, absoluteFileName, content, os.FileMode(0o644))

				_, err := sctrl.Reconcile(context.Background(), request)
				require.NoError(t, err)
			}
		})
	}
}

func TestJailedConfigReconciler_Reconfigure(t *testing.T) {
	dirName := "/etc"
	fileName := "/etc/config.txt"
	content := "config data"
	keys := jailedpayload.ReconfigureKeys{Immediate: "immediate-1", Deferred: "deferred-1"}

	sctrl, request, slurmapi, fs, clock := prepareTest(
		t,
		withConfigMapData(map[string]string{
			fileName: content,
		}),
		withReconfigureKeys(keys),
	)

	prepareFs(fs, dirName, fileName, []byte(content), os.FileMode(0o644))
	prepareSlurmApi(slurmapi, clock)

	result, err := sctrl.Reconcile(context.Background(), request)
	require.NoError(t, err)
	require.Zero(t, result.RequeueAfter)

	jailedConfig := &slurmv1alpha1.JailedConfig{}
	require.NoError(t, sctrl.Client.Get(context.Background(), request.NamespacedName, jailedConfig))
	require.NotNil(t, jailedConfig.Status.Reconfigured)
	require.Equal(t, keys.Immediate, jailedConfig.Status.Reconfigured.ImmediateKey)
	require.Equal(t, keys.Deferred, jailedConfig.Status.Reconfigured.DeferredKey)
	require.True(t, jailedConfig.Status.Reconfigured.Time.Time.Equal(testStart))
	require.Nil(t, jailedConfig.Status.PendingReconfigure)
	condition := meta.FindStatusCondition(jailedConfig.Status.Conditions, string(slurmv1alpha1.Reconfigured))
	require.NotNil(t, condition)
	require.Equal(t, metav1.ConditionTrue, condition.Status)
	require.Equal(t, slurmv1alpha1.ReasonSuccess, condition.Reason)
}

// A status written before reconfigure keys existed carries conditions nothing updates anymore.
func TestJailedConfigReconciler_DropsObsoleteConditions(t *testing.T) {
	sctrl, request, _, _, _ := prepareTest( //nolint:dogsled
		t,
		withStatus(slurmv1alpha1.JailedConfigStatus{
			Conditions: []metav1.Condition{
				{Type: "UpdateActionsCompleted", Status: metav1.ConditionTrue, Reason: "Success", LastTransitionTime: metav1.NewTime(testStart)},
				{Type: "ReconfigurePerformed", Status: metav1.ConditionFalse, Reason: "Refresh", LastTransitionTime: metav1.NewTime(testStart)},
			},
		}),
	)

	_, err := sctrl.Reconcile(context.Background(), request)
	require.NoError(t, err)

	jailedConfig := &slurmv1alpha1.JailedConfig{}
	require.NoError(t, sctrl.Client.Get(context.Background(), request.NamespacedName, jailedConfig))
	var types []string
	for _, condition := range jailedConfig.Status.Conditions {
		types = append(types, condition.Type)
	}
	assert.ElementsMatch(t, []string{string(slurmv1alpha1.FilesWritten), string(slurmv1alpha1.Reconfigured)}, types)
}

// A config of another cluster in the same namespace is not this controller's to write.
func TestJailedConfigReconciler_IgnoresOtherClusters(t *testing.T) {
	sctrl, request, _, _, _ := prepareTest( //nolint:dogsled
		t,
		withConfigMapData(map[string]string{"/etc/config.txt": "config data"}),
		func(args *testOptions) {
			args.jailedConfig.Labels[consts.LabelInstanceKey] = "other-cluster"
		},
	)

	_, err := sctrl.Reconcile(context.Background(), request)
	require.NoError(t, err)

	jailedConfig := &slurmv1alpha1.JailedConfig{}
	require.NoError(t, sctrl.Client.Get(context.Background(), request.NamespacedName, jailedConfig))
	assert.Empty(t, jailedConfig.Status.Conditions)
}

func TestJailedConfigReconciler_MissingConfigMapKeyInItems(t *testing.T) {
	sctrl, request, _, _, _ := prepareTest( //nolint:dogsled
		t,
		withConfigMapData(map[string]string{
			"foo": "",
		}),
		withItems([]corev1.KeyToPath{{
			Key:  "bar",
			Path: "/etc/config.txt",
		}}),
	)

	_, err := sctrl.Reconcile(context.Background(), request)
	require.ErrorContains(t, err, "references non-existent config key")
}
