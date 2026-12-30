/*
Copyright 2016 The Kubernetes Authors All rights reserved.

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

package k8sclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestGetTarget(t *testing.T) {
	testCases := []struct {
		target   string
		expKind  string
		expName  string
		expError bool
	}{
		{
			"deployment/anything",
			"deployment",
			"anything",
			false,
		},
		{
			"replicationcontroller/anotherthing",
			"replicationcontroller",
			"anotherthing",
			false,
		},
		{
			"replicationcontroller",
			"",
			"",
			true,
		},
		{
			"replicaset/anything/what",
			"",
			"",
			true,
		},
	}

	for _, tc := range testCases {
		res, err := getTarget(tc.target)
		if err != nil && !tc.expError {
			t.Errorf("Expect no error, got error for target: %v", tc.target)
			continue
		} else if err == nil && tc.expError {
			t.Errorf("Expect error, got no error for target: %v", tc.target)
			continue
		}
		if res.kind != tc.expKind || res.name != tc.expName {
			t.Errorf("Expect kind: %v, name: %v\ngot kind: %v, name: %v", tc.expKind, tc.expName, res.kind, res.name)
		}
	}
}

func TestGetScaleTargets(t *testing.T) {
	testCases := []struct {
		target          string
		expScaleTargets *scaleTargets
		expError        bool
	}{
		{
			"deployment/anything",
			&scaleTargets{
				targets: []target{
					{kind: "deployment", name: "anything"},
				},
			},
			false,
		},
		{
			"deployment/first,deployment/second",
			&scaleTargets{
				targets: []target{
					{kind: "deployment", name: "first"},
					{kind: "deployment", name: "second"},
				},
			},
			false,
		},
		{
			"deployment/first, deployment/second",
			&scaleTargets{
				targets: []target{
					{kind: "deployment", name: "first"},
					{kind: "deployment", name: "second"},
				},
			},
			false,
		},
		{
			"deployment/first deployment/second",
			&scaleTargets{
				targets: []target{
					{kind: "deployment", name: "first"},
					{kind: "deployment", name: "second"},
				},
			},
			true,
		},
	}

	for _, tc := range testCases {
		res, err := getScaleTargets(tc.target, "default")
		if err != nil && !tc.expError {
			t.Errorf("Expect no error, got error for target: %v", tc.target)
			continue
		} else if err == nil && tc.expError {
			t.Errorf("Expect error, got no error for target: %v", tc.target)
			continue
		}
		if len(res.targets) != len(tc.expScaleTargets.targets) && !tc.expError {
			t.Errorf("Expected targets vs resulted targets should be the same length: %v vs %v", len(tc.expScaleTargets.targets), len(res.targets))
			continue
		}
		for i, resTarget := range res.targets {
			if resTarget.kind != tc.expScaleTargets.targets[i].kind ||
				resTarget.name != tc.expScaleTargets.targets[i].name {
				t.Errorf("Expect kind: %v, name: %v\ngot kind: %v, name: %v", tc.expScaleTargets.targets[i].kind,
					tc.expScaleTargets.targets[i].name, resTarget.kind, resTarget.name)
			}
		}
	}
}

func TestNewK8sClient(t *testing.T) {
	client := fake.NewSimpleClientset()

	// Create the test nodes beforehand.
	nodeLabels := "app=autoscaler"
	q1, _ := resource.ParseQuantity("1000m")
	q2, _ := resource.ParseQuantity("2000m")
	q3, _ := resource.ParseQuantity("3000m")
	q4, _ := resource.ParseQuantity("4000m")

	readyConditions := []v1.NodeCondition{
		{Type: v1.NodeReady, Status: v1.ConditionTrue},
	}
	notReadyConditions := []v1.NodeCondition{
		{Type: v1.NodeReady, Status: v1.ConditionFalse},
	}

	testNode1 := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-node-1",
			Labels: map[string]string{
				"app": "autoscaler",
			},
			Annotations: map[string]string{
				"eating-memory": "a-lot",
				"oom":           "on-the-way",
			},
		},
		Spec: v1.NodeSpec{
			Unschedulable: false,
			PodCIDR:       "10.0.1.0/24",
		},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU: q1,
			},
			Phase:      v1.NodeRunning,
			Conditions: readyConditions,
		},
	}
	testNode2 := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-node-2",
			Labels: map[string]string{
				"app": "autoscaler",
			},
			Annotations: map[string]string{
				"eating-memory": "a-lot",
				"oom":           "on-the-way",
			},
		},
		Spec: v1.NodeSpec{
			Unschedulable: false,
			PodCIDR:       "10.0.2.0/24",
		},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU: q2,
			},
			Phase:      v1.NodeRunning,
			Conditions: readyConditions,
		},
	}
	// testNode3 has Unschedulable set to true.
	testNode3 := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-node-3",
			Labels: map[string]string{
				"app": "autoscaler",
			},
			Annotations: map[string]string{
				"eating-memory": "a-lot",
				"oom":           "on-the-way",
			},
		},
		Spec: v1.NodeSpec{
			Unschedulable: true,
			PodCIDR:       "10.0.3.0/24",
		},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU: q3,
			},
			Phase: v1.NodeRunning,
		},
	}
	// testNode4 uses labels that don't match.
	testNode4 := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-node-4",
			Labels: map[string]string{
				"app": "something-else",
			},
			Annotations: map[string]string{
				"eating-memory": "a-lot",
				"oom":           "on-the-way",
			},
		},
		Spec: v1.NodeSpec{
			Unschedulable: false,
			PodCIDR:       "10.0.4.0/24",
		},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU: q4,
			},
			Phase: v1.NodeRunning,
		},
	}
	// testNode5 has Unschedulable set to false, but it's not Ready according to Status.Conditions.
	testNode5 := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-node-5",
			Labels: map[string]string{
				"app": "autoscaler",
			},
			Annotations: map[string]string{
				"eating-memory": "a-lot",
				"oom":           "on-the-way",
			},
		},
		Spec: v1.NodeSpec{
			Unschedulable: false,
			PodCIDR:       "10.0.3.0/24",
		},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU: q3,
			},
			Phase:      v1.NodeRunning,
			Conditions: notReadyConditions,
		},
	}

	for _, node := range []*v1.Node{testNode1, testNode2, testNode3, testNode4, testNode5} {
		_, err := client.CoreV1().Nodes().Create(context.Background(), node, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}

	k8sClient, err := NewK8sClient(client, "test-namespace", "deployment/test-target", nodeLabels)
	if err != nil {
		t.Fatal(err)
	}
	status, err := k8sClient.GetClusterStatus()
	if err != nil {
		t.Fatal(err)
	}
	if status.TotalNodes != 4 {
		t.Errorf("status.TotalNodes=%v, want 3", status.TotalNodes)
	}
	if status.SchedulableNodes != 2 {
		t.Errorf("status.SchedulableNodes=%v, want 2", status.SchedulableNodes)
	}
	if status.TotalCores != 9 {
		t.Errorf("status.TotalCores=%v, want 6", status.TotalCores)
	}
	if status.SchedulableCores != 3 {
		t.Errorf("status.SchedulableCore=%v, want 3", status.SchedulableCores)
	}
}

func TestGetTrimmedNodeClients(t *testing.T) {
	client := fake.NewSimpleClientset()

	// Create the test node beforehand.
	q1, _ := resource.ParseQuantity("1000m")
	testNode1 := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-node-1",
			Labels: map[string]string{
				"app": "autoscaler",
			},
			Annotations: map[string]string{
				"eating-memory": "a-lot",
				"oom":           "on-the-way",
			},
		},
		Spec: v1.NodeSpec{
			Unschedulable: false,
			PodCIDR:       "10.0.1.0/24",
		},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU: q1,
			},
			Phase: v1.NodeRunning,
		},
	}
	_, err := client.CoreV1().Nodes().Create(context.Background(), testNode1, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Start the informer.
	labelOptions := informers.WithTweakListOptions(func(opts *metav1.ListOptions) {})
	factory, nodelister, err := getTrimmedNodeClients(client, labelOptions)
	if err != nil {
		t.Fatal(err)
	}
	stopCh := make(chan struct{})
	factory.Start(stopCh)
	factory.WaitForCacheSync(stopCh)

	// Now check if all of objectMeta, spec and status have unneeded fields trimmed.
	nodes, err := nodelister.List(labels.NewSelector())
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 {
		t.Fatalf("len(nodes)=%v, want 1", len(nodes))
	}
	node := nodes[0]
	if node.Annotations != nil {
		t.Errorf("node.ObjectMeta is not trimmed. Got %+v", node.ObjectMeta)
	}
	if node.Spec.PodCIDR != "" {
		t.Errorf("node.Spec is not trimmed. Got %+v", node.Spec)
	}
	if node.Status.Phase != "" {
		t.Errorf("node.Status is not trimmed. Got %+v", node.Status)
	}
}

type fakeScaleEventServer struct {
	mu       sync.Mutex
	replicas map[string]int32
	events   []v1.Event
	onScale  func(method, path string) (code int, reason metav1.StatusReason, msg string)
	eventErr int
	srv      *httptest.Server
}

func newFakeScaleEventServer(t *testing.T, initial map[string]int32) *fakeScaleEventServer {
	t.Helper()
	f := &fakeScaleEventServer{replicas: initial}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		f.mu.Lock()
		defer f.mu.Unlock()

		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/events") {
			if f.eventErr != 0 {
				writeAPIStatus(w, f.eventErr, metav1.StatusReasonForbidden, "events forbidden")
				return
			}
			var ev v1.Event
			if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.events = append(f.events, ev)
			_ = json.NewEncoder(w).Encode(&ev)
			return
		}

		if f.onScale != nil {
			if code, reason, msg := f.onScale(r.Method, r.URL.Path); code != 0 {
				writeAPIStatus(w, code, reason, msg)
				return
			}
		}

		scaleAPIVersion := "autoscaling/v1"
		if strings.HasPrefix(r.URL.Path, "/apis/extensions/v1beta1/") {
			scaleAPIVersion = "extensions/v1beta1"
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(&autoscalingv1.Scale{
				TypeMeta:   metav1.TypeMeta{APIVersion: scaleAPIVersion, Kind: "Scale"},
				ObjectMeta: metav1.ObjectMeta{Name: "target", Namespace: "kube-system", UID: types.UID("uid-1"), ResourceVersion: "10"},
				Spec:       autoscalingv1.ScaleSpec{Replicas: f.replicas[r.URL.Path]},
			})
			return
		}
		if r.Method == http.MethodPut {
			var sc autoscalingv1.Scale
			if err := json.NewDecoder(r.Body).Decode(&sc); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.replicas[r.URL.Path] = sc.Spec.Replicas
			sc.TypeMeta = metav1.TypeMeta{APIVersion: scaleAPIVersion, Kind: "Scale"}
			sc.ResourceVersion = "11"
			_ = json.NewEncoder(w).Encode(&sc)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func writeAPIStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, msg string) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(&metav1.Status{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status:   metav1.StatusFailure,
		Code:     int32(code),
		Reason:   reason,
		Message:  msg,
	})
}

func (f *fakeScaleEventServer) newClient(t *testing.T, targets string) *k8sClient {
	t.Helper()
	cs, err := kubernetes.NewForConfig(&rest.Config{
		Host:          f.srv.URL,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := getScaleTargets(targets, "kube-system")
	if err != nil {
		t.Fatal(err)
	}
	return &k8sClient{
		scaleTargets:  st,
		clientset:     cs,
		clusterStatus: &ClusterStatus{TotalNodes: 10, SchedulableNodes: 8, TotalCores: 40, SchedulableCores: 32},
		emitEvents:    true,
	}
}

func TestUpdateReplicasEvents(t *testing.T) {
	const deployPath = "/apis/apps/v1/namespaces/kube-system/deployments/my-app/scale"
	f := newFakeScaleEventServer(t, map[string]int32{deployPath: 2})
	cli := f.newClient(t, "deployment/my-app")

	// Steady state emits no Event.
	if err := cli.UpdateReplicas(2); err != nil || len(f.events) != 0 {
		t.Fatalf("steady state: err=%v events=%d", err, len(f.events))
	}

	// Rescale emits Normal SuccessfulRescale with cluster status reason and target metadata.
	if err := cli.UpdateReplicas(4); err != nil {
		t.Fatalf("UpdateReplicas(4) error = %v", err)
	}
	if len(f.events) != 1 || f.events[0].Type != v1.EventTypeNormal || f.events[0].Reason != "SuccessfulRescale" ||
		f.events[0].InvolvedObject.Kind != "Deployment" || f.events[0].InvolvedObject.APIVersion != "apps/v1" ||
		f.events[0].InvolvedObject.ResourceVersion != "11" ||
		!strings.Contains(f.events[0].Message, "New size: 4; reason: cluster status (SchedulableNodes=8, TotalNodes=10, SchedulableCores=32, TotalCores=40)") {
		t.Fatalf("unexpected SuccessfulRescale event: %+v", f.events)
	}

	// Repeated identical PUT failures emit once and deduplicate in memory.
	f.onScale = func(method, _ string) (int, metav1.StatusReason, string) {
		if method == http.MethodPut {
			return http.StatusInternalServerError, metav1.StatusReasonInternalError, "scale write failed"
		}
		return 0, "", ""
	}
	if err := cli.UpdateReplicas(5); err == nil {
		t.Fatal("expected PUT error")
	}
	if err := cli.UpdateReplicas(5); err == nil {
		t.Fatal("expected second PUT error")
	}
	if len(f.events) != 2 || f.events[1].Type != v1.EventTypeWarning || f.events[1].Reason != "FailedRescale" {
		t.Fatalf("expected 1 deduplicated FailedRescale event, got %+v", f.events)
	}

	// Event RBAC 403 must be non-fatal to scaling.
	f.onScale = nil
	f.eventErr = http.StatusForbidden
	if err := cli.UpdateReplicas(6); err != nil {
		t.Fatalf("scaling failed when /events returned 403: %v", err)
	}
}

func TestUpdateReplicasMultiTargetAndAPIGroups(t *testing.T) {
	const (
		rsPath = "/apis/apps/v1/namespaces/kube-system/replicasets/rs-a/scale"
		ssPath = "/apis/apps/v1/namespaces/kube-system/statefulsets/ss-c/scale"
		rcPath = "/api/v1/namespaces/kube-system/replicationcontrollers/rc-b/scale"
	)
	f := newFakeScaleEventServer(t, map[string]int32{rsPath: 1, ssPath: 1, rcPath: 1})
	cli := f.newClient(t, "replicaset/rs-a,statefulset/ss-c,replicationcontroller/rc-b")

	if err := cli.UpdateReplicas(3); err != nil {
		t.Fatalf("UpdateReplicas(3) error = %v", err)
	}
	if len(f.events) != 3 ||
		f.events[0].InvolvedObject.Kind != "ReplicaSet" || f.events[0].InvolvedObject.APIVersion != "apps/v1" ||
		f.events[1].InvolvedObject.Kind != "StatefulSet" || f.events[1].InvolvedObject.APIVersion != "apps/v1" ||
		f.events[2].InvolvedObject.Kind != "ReplicationController" || f.events[2].InvolvedObject.APIVersion != "v1" {
		t.Fatalf("unexpected multi-target events: %+v", f.events)
	}

	// ReplicationController 403 must NOT fall back to extensions/v1beta1.
	f.onScale = func(_, path string) (int, metav1.StatusReason, string) {
		if path == rcPath {
			return http.StatusForbidden, metav1.StatusReasonForbidden, "rc forbidden"
		}
		return 0, "", ""
	}
	if err := cli.UpdateReplicas(4); err == nil {
		t.Fatal("expected 403 error on ReplicationController")
	}
	last := f.events[len(f.events)-1]
	if last.Reason != "FailedRescale" || last.InvolvedObject.APIVersion != "v1" {
		t.Fatalf("unexpected RC failure event: %+v", last)
	}
}

func TestUpdateReplicasExtensionsV1beta1FallbackEvents(t *testing.T) {
	const (
		appsPath = "/apis/apps/v1/namespaces/kube-system/deployments/my-app/scale"
		extPath  = "/apis/extensions/v1beta1/namespaces/kube-system/deployments/my-app/scale"
	)
	f := newFakeScaleEventServer(t, map[string]int32{extPath: 1})
	f.onScale = func(_, path string) (int, metav1.StatusReason, string) {
		if path == appsPath {
			return http.StatusForbidden, metav1.StatusReasonForbidden, "apps/v1 forbidden"
		}
		return 0, "", ""
	}
	cli := f.newClient(t, "deployment/my-app")

	// Fallback succeeds -> emits SuccessfulRescale against extensions/v1beta1.
	if err := cli.UpdateReplicas(3); err != nil {
		t.Fatalf("fallback UpdateReplicas(3) error = %v", err)
	}
	if len(f.events) != 1 || f.events[0].Reason != "SuccessfulRescale" || f.events[0].InvolvedObject.APIVersion != "extensions/v1beta1" {
		t.Fatalf("unexpected fallback success event: %+v", f.events)
	}

	// Fallback returns 404 (modern K8s 1.16+) -> reports original apps/v1 Forbidden against apps/v1.
	f.onScale = func(_, path string) (int, metav1.StatusReason, string) {
		if path == appsPath {
			return http.StatusForbidden, metav1.StatusReasonForbidden, "apps/v1 forbidden"
		}
		return http.StatusNotFound, metav1.StatusReasonNotFound, "extensions/v1beta1 not found"
	}
	if err := cli.UpdateReplicas(4); err == nil {
		t.Fatal("expected error when fallback returns 404")
	}
	if len(f.events) != 2 || f.events[1].Reason != "FailedRescale" ||
		f.events[1].InvolvedObject.APIVersion != "apps/v1" ||
		!strings.Contains(f.events[1].Message, "apps/v1 forbidden") {
		t.Fatalf("unexpected 403+404 fallback failure event: %+v", f.events)
	}
}

func TestRecordConfigMapEvent(t *testing.T) {
	f := newFakeScaleEventServer(t, nil)
	cli := f.newClient(t, "deployment/my-app")
	cm := &v1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "my-cpa", Namespace: "kube-system", UID: "cm-uid", ResourceVersion: "7"}}

	cli.RecordConfigMapEvent(cm, v1.EventTypeWarning, "InvalidAutoscalerConfig", "bad json")
	cli.RecordConfigMapEvent(cm, v1.EventTypeWarning, "InvalidAutoscalerConfig", "bad json")
	if len(f.events) != 1 || f.events[0].InvolvedObject.Kind != "ConfigMap" || f.events[0].Reason != "InvalidAutoscalerConfig" {
		t.Fatalf("expected 1 deduplicated ConfigMap event, got %+v", f.events)
	}

	// Bumping ResourceVersion with the same reason/message (e.g. Off->Auto->Off within dedup window) re-emits.
	cm.ResourceVersion = "8"
	cli.RecordConfigMapEvent(cm, v1.EventTypeWarning, "InvalidAutoscalerConfig", "bad json")
	if len(f.events) != 2 || f.events[1].InvolvedObject.ResourceVersion != "8" {
		t.Fatalf("expected re-emit on ResourceVersion bump, got %+v", f.events)
	}
}

func TestEmitEventsDisabledByDefault(t *testing.T) {
	const deployPath = "/apis/apps/v1/namespaces/kube-system/deployments/my-app/scale"
	f := newFakeScaleEventServer(t, map[string]int32{deployPath: 2})
	cli := f.newClient(t, "deployment/my-app")
	cli.SetEmitEvents(false)

	if err := cli.UpdateReplicas(4); err != nil {
		t.Fatalf("UpdateReplicas(4) error = %v", err)
	}
	cm := &v1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "my-cpa", Namespace: "kube-system", UID: "cm-uid", ResourceVersion: "1"}}
	cli.RecordConfigMapEvent(cm, v1.EventTypeWarning, "InvalidAutoscalerConfig", "bad json")

	f.onScale = func(method, _ string) (int, metav1.StatusReason, string) {
		if method == http.MethodPut {
			return http.StatusInternalServerError, metav1.StatusReasonInternalError, "scale write failed"
		}
		return 0, "", ""
	}
	if err := cli.UpdateReplicas(5); err == nil {
		t.Fatal("expected PUT error")
	}
	if len(f.events) != 0 {
		t.Fatalf("expected 0 events when emitEvents=false, got %+v", f.events)
	}
}
