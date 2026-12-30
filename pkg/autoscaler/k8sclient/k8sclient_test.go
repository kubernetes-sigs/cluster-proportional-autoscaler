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
	"sync/atomic"
	"testing"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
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

func writeTestAPIStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(&metav1.Status{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status:   metav1.StatusFailure,
		Code:     int32(code),
		Reason:   reason,
		Message:  msg,
	})
}

func newTestHTTPK8sClient(t *testing.T, serverURL, targetStr string, reqTimeout time.Duration) *k8sClient {
	t.Helper()
	cs, err := kubernetes.NewForConfig(&rest.Config{
		Host:          serverURL,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := getScaleTargets(targetStr, "kube-system")
	if err != nil {
		t.Fatal(err)
	}
	return &k8sClient{
		scaleTargets:   st,
		clientset:      cs,
		clusterStatus:  &ClusterStatus{TotalNodes: 10, SchedulableNodes: 10, TotalCores: 40, SchedulableCores: 40},
		requestTimeout: reqTimeout,
	}
}

func TestUpdateTargetReplicasConflictRetry(t *testing.T) {
	t.Run("apps/v1 retries 409 conflict with GET and PUT", func(t *testing.T) {
		var mu sync.Mutex
		replicas := int32(68)
		rv := 1
		conflictsLeft := 2
		var gets, puts int

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch {
				t.Errorf("unexpected PATCH request to %s; RBAC only allows GET and PUT", r.URL.Path)
			}
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch r.Method {
			case http.MethodGet:
				gets++
				_ = json.NewEncoder(w).Encode(&autoscalingv1.Scale{
					TypeMeta:   metav1.TypeMeta{APIVersion: "autoscaling/v1", Kind: "Scale"},
					ObjectMeta: metav1.ObjectMeta{Name: "kube-dns", Namespace: "kube-system", ResourceVersion: string(rune('0' + rv))},
					Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
				})
			case http.MethodPut:
				puts++
				var sc autoscalingv1.Scale
				if err := json.NewDecoder(r.Body).Decode(&sc); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if conflictsLeft > 0 {
					conflictsLeft--
					rv++
					writeTestAPIStatus(w, http.StatusConflict, metav1.StatusReasonConflict, "object has been modified")
					return
				}
				if sc.ResourceVersion != string(rune('0'+rv)) {
					writeTestAPIStatus(w, http.StatusConflict, metav1.StatusReasonConflict, "stale resourceVersion")
					return
				}
				replicas = sc.Spec.Replicas
				_ = json.NewEncoder(w).Encode(&sc)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		cli := newTestHTTPK8sClient(t, srv.URL, "deployment/kube-dns", 2*time.Second)
		prev, err := cli.UpdateTargetReplicas(96, cli.scaleTargets.targets[0])
		if err != nil {
			t.Fatalf("UpdateTargetReplicas(96) error = %v", err)
		}
		if prev != 68 {
			t.Errorf("prevReplicas = %d, want 68", prev)
		}
		mu.Lock()
		defer mu.Unlock()
		if replicas != 96 || gets != 3 || puts != 3 {
			t.Errorf("got replicas=%d gets=%d puts=%d, want 96, 3, 3", replicas, gets, puts)
		}
	})

	t.Run("exits cleanly if concurrent writer reaches expected replicas", func(t *testing.T) {
		var mu sync.Mutex
		replicas := int32(68)
		var gets, puts int

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch r.Method {
			case http.MethodGet:
				gets++
				_ = json.NewEncoder(w).Encode(&autoscalingv1.Scale{
					TypeMeta:   metav1.TypeMeta{APIVersion: "autoscaling/v1", Kind: "Scale"},
					ObjectMeta: metav1.ObjectMeta{Name: "kube-dns", Namespace: "kube-system", ResourceVersion: "1"},
					Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
				})
			case http.MethodPut:
				puts++
				replicas = 96
				writeTestAPIStatus(w, http.StatusConflict, metav1.StatusReasonConflict, "object has been modified")
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		cli := newTestHTTPK8sClient(t, srv.URL, "deployment/kube-dns", 2*time.Second)
		prev, err := cli.UpdateTargetReplicas(96, cli.scaleTargets.targets[0])
		if err != nil {
			t.Fatalf("UpdateTargetReplicas(96) error = %v", err)
		}
		if prev != 96 {
			t.Errorf("prevReplicas = %d, want 96", prev)
		}
		mu.Lock()
		defer mu.Unlock()
		if gets != 2 || puts != 1 {
			t.Errorf("got gets=%d puts=%d, want 2, 1", gets, puts)
		}
	})

	t.Run("returns conflict error when retries are exhausted", func(t *testing.T) {
		var puts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(&autoscalingv1.Scale{
					TypeMeta:   metav1.TypeMeta{APIVersion: "autoscaling/v1", Kind: "Scale"},
					ObjectMeta: metav1.ObjectMeta{Name: "kube-dns", Namespace: "kube-system", ResourceVersion: "1"},
					Spec:       autoscalingv1.ScaleSpec{Replicas: 2},
				})
			case http.MethodPut:
				puts.Add(1)
				writeTestAPIStatus(w, http.StatusConflict, metav1.StatusReasonConflict, "persistent conflict")
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		cli := newTestHTTPK8sClient(t, srv.URL, "deployment/kube-dns", 2*time.Second)
		_, err := cli.UpdateTargetReplicas(4, cli.scaleTargets.targets[0])
		if !apierrors.IsConflict(err) {
			t.Fatalf("expected Conflict error, got %v", err)
		}
		if puts.Load() < 2 {
			t.Errorf("expected multiple PUT retry attempts, got %d", puts.Load())
		}
	})

	t.Run("extensions/v1beta1 fallback retries 409 conflict", func(t *testing.T) {
		var mu sync.Mutex
		replicas := int32(2)
		conflictsLeft := 1
		var extPuts int

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/apis/apps/v1/") {
				writeTestAPIStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden, "apps/v1 forbidden")
				return
			}
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(&autoscalingv1.Scale{
					TypeMeta:   metav1.TypeMeta{APIVersion: "extensions/v1beta1", Kind: "Scale"},
					ObjectMeta: metav1.ObjectMeta{Name: "kube-dns", Namespace: "kube-system", ResourceVersion: "1"},
					Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
				})
			case http.MethodPut:
				extPuts++
				var sc autoscalingv1.Scale
				_ = json.NewDecoder(r.Body).Decode(&sc)
				if conflictsLeft > 0 {
					conflictsLeft--
					writeTestAPIStatus(w, http.StatusConflict, metav1.StatusReasonConflict, "modified")
					return
				}
				replicas = sc.Spec.Replicas
				_ = json.NewEncoder(w).Encode(&sc)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		cli := newTestHTTPK8sClient(t, srv.URL, "deployment/kube-dns", 2*time.Second)
		prev, err := cli.UpdateTargetReplicas(5, cli.scaleTargets.targets[0])
		if err != nil {
			t.Fatalf("fallback UpdateTargetReplicas(5) error = %v", err)
		}
		if prev != 2 {
			t.Errorf("prevReplicas = %d, want 2", prev)
		}
		mu.Lock()
		defer mu.Unlock()
		if replicas != 5 || extPuts != 2 {
			t.Errorf("got replicas=%d extPuts=%d, want 5, 2", replicas, extPuts)
		}
	})
}

func TestK8sClientRequestTimeout(t *testing.T) {
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(unblock)
		srv.Close()
	}()

	cli := newTestHTTPK8sClient(t, srv.URL, "deployment/kube-dns", 100*time.Millisecond)
	start := time.Now()
	if _, err := cli.FetchConfigMap("kube-system", "kube-dns-autoscaler"); err == nil {
		t.Fatal("expected timeout error from FetchConfigMap")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("FetchConfigMap took %v, expected ~100ms timeout", elapsed)
	}

	start = time.Now()
	if err := cli.UpdateReplicas(3); err == nil {
		t.Fatal("expected timeout error from UpdateReplicas")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("UpdateReplicas took %v, expected ~100ms timeout", elapsed)
	}
}
