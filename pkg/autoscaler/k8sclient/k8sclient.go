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
	"fmt"
	"strings"
	"sync"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	v1 "k8s.io/api/core/v1"
	extensionsv1beta1 "k8s.io/api/extensions/v1beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"

	"github.com/golang/glog"
)

// ConfigMapEventRecorder is implemented by K8sClient implementations that can emit
// Kubernetes Events referencing the autoscaler ConfigMap.
type ConfigMapEventRecorder interface {
	RecordConfigMapEvent(cm *v1.ConfigMap, eventType, reason, message string)
}

const (
	eventRecordTimeout   = 5 * time.Second
	eventDedupWindow     = 30 * time.Minute
	eventSourceComponent = "cluster-proportional-autoscaler"
)

type lastEvent struct {
	uid             types.UID
	resourceVersion string
	eventType       string
	reason          string
	message         string
	at              time.Time
}

// K8sClient - Wraps all needed client functionalities for autoscaler
type K8sClient interface {
	// FetchConfigMap fetches the requested configmap from the Apiserver
	FetchConfigMap(namespace, configmap string) (*v1.ConfigMap, error)
	// CreateConfigMap creates a configmap with given namespace, name and params
	CreateConfigMap(namespace, configmap string, params map[string]string) (*v1.ConfigMap, error)
	// UpdateConfigMap updates a configmap with given namespace, name and params
	UpdateConfigMap(namespace, configmap string, params map[string]string) (*v1.ConfigMap, error)
	// GetClusterStatus counts schedulable nodes and cores in the cluster
	GetClusterStatus() (clusterStatus *ClusterStatus, err error)
	// GetNamespace returns the namespace of target resource.
	GetNamespace() (namespace string)
	// UpdateReplicas updates the number of replicas for the resource and return the previous replicas count
	UpdateReplicas(expReplicas int32) (err error)
}

// k8sClient - Wraps all Kubernetes API client functionalities
type k8sClient struct {
	scaleTargets  *scaleTargets
	clientset     kubernetes.Interface
	clusterStatus *ClusterStatus
	nodeLister    corelisters.NodeLister
	stopCh        chan struct{}
	stopOnce      sync.Once
	compact       *compactNodeSource
	emitEvents    bool
	eventSeq      uint64
	lastEvents    map[string]lastEvent
}

// SetEmitEvents enables or disables best-effort Kubernetes Event emission.
func (k *k8sClient) SetEmitEvents(enabled bool) {
	k.emitEvents = enabled
}

// Stop terminates background node watch/informer goroutines owned by this client.
func (k *k8sClient) Stop() {
	k.stopOnce.Do(func() {
		if k.compact != nil {
			k.compact.stop()
		}
		if k.stopCh != nil {
			close(k.stopCh)
		}
	})
}

func getTrimmedNodeClients(clientset kubernetes.Interface, labelOptions informers.SharedInformerOption) (informers.SharedInformerFactory, corelisters.NodeLister, error) {
	factory := informers.NewSharedInformerFactoryWithOptions(clientset, 0, labelOptions)
	nodeInformer := factory.Core().V1().Nodes().Informer()
	err := nodeInformer.SetTransform(func(obj any) (any, error) {
		// Trimming unneeded fields to reduce memory consumption under large-scale.
		if node, ok := obj.(*v1.Node); ok {
			node.ObjectMeta = metav1.ObjectMeta{
				Name: node.Name,
			}
			node.Spec = v1.NodeSpec{
				Unschedulable: node.Spec.Unschedulable,
			}
			node.Status = v1.NodeStatus{
				Allocatable: node.Status.Allocatable,
				Conditions:  node.Status.Conditions,
			}
		}
		return obj, nil
	})
	if err != nil {
		return nil, nil, err
	}
	nodeLister := factory.Core().V1().Nodes().Lister()
	return factory, nodeLister, nil
}

// NewK8sClient gives a k8sClient with the given dependencies.
func NewK8sClient(clientset kubernetes.Interface, namespace, target string, nodelabels string) (K8sClient, error) {
	// Start the informer to list and watch nodes.
	stopCh := make(chan struct{})
	labelOptions := informers.WithTweakListOptions(func(opts *metav1.ListOptions) {
		opts.LabelSelector = nodelabels
	})
	factory, nodeLister, err := getTrimmedNodeClients(clientset, labelOptions)
	if err != nil {
		return nil, err
	}
	factory.Start(stopCh)
	factory.WaitForCacheSync(stopCh)

	scaleTargets, err := getScaleTargets(target, namespace)
	if err != nil {
		return nil, err
	}

	return &k8sClient{
		scaleTargets: scaleTargets,
		clientset:    clientset,
		nodeLister:   nodeLister,
		stopCh:       stopCh,
	}, nil
}

// NewK8sClientWithCompactNodeSource creates a k8sClient whose node status comes from the compact
// streamed protobuf LIST + WATCH node source instead of a Node informer cache.
func NewK8sClientWithCompactNodeSource(clientset kubernetes.Interface, namespace, target string, nodelabels string) (K8sClient, error) {
	if clientset == nil || clientset.CoreV1().RESTClient() == nil {
		return nil, fmt.Errorf("clientset has nil CoreV1 RESTClient")
	}
	scaleTargets, err := getScaleTargets(target, namespace)
	if err != nil {
		return nil, err
	}
	k := &k8sClient{
		scaleTargets: scaleTargets,
		clientset:    clientset,
		compact:      newCompactNodeSource(clientset.CoreV1().RESTClient(), nodelabels),
	}
	glog.V(0).Infof("Using compact node source (streamed protobuf LIST resourceVersion=0 + WATCH; per-node {unschedulable, ready, milliCPU}); Node informer disabled")
	if err := k.compact.ensureSynced(); err != nil {
		// Not fatal: GetClusterStatus retries the LIST on the next poll.
		glog.Errorf("Initial compact node LIST failed (will retry on next poll): %v", err)
	}
	return k, nil
}

func getScaleTargets(targets, namespace string) (*scaleTargets, error) {
	st := &scaleTargets{targets: []target{}, namespace: namespace}

	for _, el := range strings.Split(targets, ",") {
		el := strings.TrimSpace(el)
		target, err := getTarget(el)
		if err != nil {
			return &scaleTargets{}, fmt.Errorf("target format error: %v", targets)
		}
		st.targets = append(st.targets, target)
	}
	return st, nil
}

func getTarget(t string) (target, error) {
	splits := strings.Split(t, "/")
	if len(splits) != 2 {
		return target{}, fmt.Errorf("target format error: %v", t)
	}
	kind := splits[0]
	name := splits[1]
	return target{kind, name}, nil
}

type target struct {
	kind string
	name string
}

// scaleTargets stores the scalable target resources
type scaleTargets struct {
	targets   []target
	namespace string
}

func (k *k8sClient) GetNamespace() (namespace string) {
	return k.scaleTargets.namespace
}

func (k *k8sClient) FetchConfigMap(namespace, configmap string) (*v1.ConfigMap, error) {
	cm, err := k.clientset.CoreV1().ConfigMaps(namespace).Get(context.TODO(), configmap, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return cm, nil
}

func (k *k8sClient) CreateConfigMap(namespace, configmap string, params map[string]string) (*v1.ConfigMap, error) {
	providedConfigMap := v1.ConfigMap{}
	providedConfigMap.ObjectMeta.Name = configmap
	providedConfigMap.ObjectMeta.Namespace = namespace
	providedConfigMap.Data = params
	cm, err := k.clientset.CoreV1().ConfigMaps(namespace).Create(context.TODO(), &providedConfigMap, metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}
	glog.V(0).Infof("Created ConfigMap %v in namespace %v", configmap, namespace)
	return cm, nil
}

func (k *k8sClient) UpdateConfigMap(namespace, configmap string, params map[string]string) (*v1.ConfigMap, error) {
	providedConfigMap := v1.ConfigMap{}
	providedConfigMap.ObjectMeta.Name = configmap
	providedConfigMap.ObjectMeta.Namespace = namespace
	providedConfigMap.Data = params
	cm, err := k.clientset.CoreV1().ConfigMaps(namespace).Update(context.TODO(), &providedConfigMap, metav1.UpdateOptions{})
	if err != nil {
		return nil, err
	}
	glog.V(0).Infof("Updated ConfigMap %v in namespace %v", configmap, namespace)
	return cm, nil
}

func (k *k8sClient) emitEvent(ref v1.ObjectReference, eventType, reason, message string) {
	if !k.emitEvents || ref.Name == "" || k.clientset == nil || k.clientset.CoreV1() == nil {
		return
	}
	ns := ref.Namespace
	if ns == "" {
		ns = k.GetNamespace()
		ref.Namespace = ns
	}

	nowTime := time.Now()
	objKey := fmt.Sprintf("%s/%s/%s", ref.Kind, ns, ref.Name)
	if k.lastEvents == nil {
		k.lastEvents = make(map[string]lastEvent)
	}
	if prev, ok := k.lastEvents[objKey]; ok &&
		prev.uid == ref.UID &&
		prev.resourceVersion == ref.ResourceVersion &&
		prev.eventType == eventType &&
		prev.reason == reason &&
		prev.message == message &&
		nowTime.Sub(prev.at) < eventDedupWindow {
		return
	}

	k.eventSeq++
	now := metav1.NewTime(nowTime)
	ev := &v1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("%s.%x.%x", strings.ToLower(ref.Name), nowTime.UnixNano(), k.eventSeq),
			Namespace: ns,
		},
		InvolvedObject: ref,
		Reason:         reason,
		Message:        message,
		Type:           eventType,
		Source:         v1.EventSource{Component: eventSourceComponent},
		FirstTimestamp: now,
		LastTimestamp:  now,
		Count:          1,
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventRecordTimeout)
	defer cancel()
	if _, err := k.clientset.CoreV1().Events(ns).Create(ctx, ev, metav1.CreateOptions{}); err != nil {
		delete(k.lastEvents, objKey)
		glog.V(2).Infof("Failed to record Event %s on %s %s/%s: %v", reason, ref.Kind, ns, ref.Name, err)
		return
	}
	k.lastEvents[objKey] = lastEvent{
		uid:             ref.UID,
		resourceVersion: ref.ResourceVersion,
		eventType:       eventType,
		reason:          reason,
		message:         message,
		at:              nowTime,
	}
}

// RecordConfigMapEvent creates a best-effort Kubernetes Event referencing the given ConfigMap.
func (k *k8sClient) RecordConfigMapEvent(cm *v1.ConfigMap, eventType, reason, message string) {
	if cm == nil || cm.Name == "" {
		return
	}
	ns := cm.Namespace
	if ns == "" {
		ns = k.GetNamespace()
	}
	k.emitEvent(v1.ObjectReference{
		APIVersion:      "v1",
		Kind:            "ConfigMap",
		Namespace:       ns,
		Name:            cm.Name,
		UID:             cm.UID,
		ResourceVersion: cm.ResourceVersion,
	}, eventType, reason, message)
}

// ClusterStatus defines the cluster status
type ClusterStatus struct {
	TotalNodes       int32
	SchedulableNodes int32
	TotalCores       int32
	SchedulableCores int32
}

// isNodeReady checks if a node is in the "Ready" state.
func isNodeReady(node *v1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == v1.NodeReady && condition.Status == v1.ConditionTrue {
			return true
		}
	}
	return false
}

func (k *k8sClient) GetClusterStatus() (clusterStatus *ClusterStatus, err error) {
	if k.compact != nil {
		clusterStatus, err = k.compact.status()
		if err != nil {
			return nil, err
		}
		k.clusterStatus = clusterStatus
		return clusterStatus, nil
	}

	nodes, err := k.nodeLister.List(labels.NewSelector())
	if err != nil {
		return nil, err
	}

	clusterStatus = &ClusterStatus{}
	clusterStatus.TotalNodes = int32(len(nodes))
	var tc resource.Quantity
	var sc resource.Quantity
	for _, node := range nodes {
		tc.Add(node.Status.Allocatable[v1.ResourceCPU])
		if !node.Spec.Unschedulable && isNodeReady(node) {
			clusterStatus.SchedulableNodes++
			sc.Add(node.Status.Allocatable[v1.ResourceCPU])
		}
	}

	clusterStatus.TotalCores = int32(tc.Value())
	clusterStatus.SchedulableCores = int32(sc.Value())
	k.clusterStatus = clusterStatus
	return clusterStatus, nil
}

func (k *k8sClient) UpdateReplicas(expReplicas int32) (err error) {
	for _, target := range k.scaleTargets.targets {
		_, err := k.UpdateTargetReplicas(expReplicas, target)
		if err != nil {
			return err
		}
	}
	return nil
}

func targetKindAndAPIVersion(kind string) (string, string) {
	switch strings.ToLower(kind) {
	case "deployment", "deployments":
		return "Deployment", "apps/v1"
	case "replicaset", "replicasets":
		return "ReplicaSet", "apps/v1"
	case "statefulset", "statefulsets":
		return "StatefulSet", "apps/v1"
	case "replicationcontroller", "replicationcontrollers":
		return "ReplicationController", "v1"
	default:
		return kind, "apps/v1"
	}
}

func mergeScaleMeta(base, updated metav1.ObjectMeta) metav1.ObjectMeta {
	if updated.UID != "" {
		base.UID = updated.UID
	}
	if updated.ResourceVersion != "" {
		base.ResourceVersion = updated.ResourceVersion
	}
	return base
}

func (k *k8sClient) recordRescaleEvent(target target, apiVersion, kind string, meta metav1.ObjectMeta, expReplicas int32, err error) {
	if !k.emitEvents {
		return
	}
	var sn, tn, sc, tc int32
	if k.clusterStatus != nil {
		sn = k.clusterStatus.SchedulableNodes
		tn = k.clusterStatus.TotalNodes
		sc = k.clusterStatus.SchedulableCores
		tc = k.clusterStatus.TotalCores
	}
	reasonStr := fmt.Sprintf("cluster status (SchedulableNodes=%d, TotalNodes=%d, SchedulableCores=%d, TotalCores=%d)", sn, tn, sc, tc)
	ref := v1.ObjectReference{
		APIVersion:      apiVersion,
		Kind:            kind,
		Namespace:       k.GetNamespace(),
		Name:            target.name,
		UID:             meta.UID,
		ResourceVersion: meta.ResourceVersion,
	}
	if err != nil {
		k.emitEvent(ref, v1.EventTypeWarning, "FailedRescale",
			fmt.Sprintf("New size: %d; reason: %s; error: %v", expReplicas, reasonStr, err))
		return
	}
	k.emitEvent(ref, v1.EventTypeNormal, "SuccessfulRescale",
		fmt.Sprintf("New size: %d; reason: %s", expReplicas, reasonStr))
}

func (k *k8sClient) UpdateTargetReplicas(expReplicas int32, target target) (prevReplicas int32, err error) {
	kind, apiVersion := targetKindAndAPIVersion(target.kind)
	prevReplicas, meta, appsV1Err := k.updateReplicasAppsV1(expReplicas, target)
	if appsV1Err == nil {
		if expReplicas != prevReplicas {
			k.recordRescaleEvent(target, apiVersion, kind, meta, expReplicas, nil)
		}
		return prevReplicas, nil
	}
	if !apierrors.IsForbidden(appsV1Err) || (kind != "Deployment" && kind != "ReplicaSet") {
		k.recordRescaleEvent(target, apiVersion, kind, meta, expReplicas, appsV1Err)
		return 0, appsV1Err
	}
	glog.V(1).Infof("Falling back to extensions/v1beta1, error using apps/v1: %v", appsV1Err)

	const extAPIVersion = "extensions/v1beta1"
	// Fall back to using the extensions API if we get a forbidden error
	scale, err := k.getScaleExtensionsV1beta1(&target)
	if err != nil {
		evAPIVersion, reportErr := extAPIVersion, err
		if apierrors.IsNotFound(err) {
			evAPIVersion = apiVersion
			reportErr = fmt.Errorf("%v (extensions/v1beta1 fallback: %v)", appsV1Err, err)
		}
		k.recordRescaleEvent(target, evAPIVersion, kind, metav1.ObjectMeta{}, expReplicas, reportErr)
		return 0, err
	}
	prevReplicas = scale.Spec.Replicas
	if expReplicas != prevReplicas {
		glog.V(0).Infof(
			"Cluster status: SchedulableNodes[%v], TotalNodes[%v], SchedulableCores[%v], TotalCores[%v]",
			k.clusterStatus.SchedulableNodes,
			k.clusterStatus.TotalNodes,
			k.clusterStatus.SchedulableCores,
			k.clusterStatus.TotalCores)
		glog.V(0).Infof("Replicas are not as expected : updating %s/%s from %d to %d",
			target.kind,
			target.name,
			prevReplicas,
			expReplicas)
		scale.Spec.Replicas = expReplicas
		updatedScale, err := k.updateScaleExtensionsV1beta1(&target, scale)
		if err != nil {
			k.recordRescaleEvent(target, extAPIVersion, kind, scale.ObjectMeta, expReplicas, err)
			return 0, err
		}
		resMeta := scale.ObjectMeta
		if updatedScale != nil {
			resMeta = mergeScaleMeta(resMeta, updatedScale.ObjectMeta)
		}
		k.recordRescaleEvent(target, extAPIVersion, kind, resMeta, expReplicas, nil)
	}
	return prevReplicas, nil
}

func (k *k8sClient) getScaleExtensionsV1beta1(target *target) (*extensionsv1beta1.Scale, error) {
	opt := metav1.GetOptions{}
	switch strings.ToLower(target.kind) {
	case "deployment", "deployments":
		return k.clientset.ExtensionsV1beta1().Deployments(k.scaleTargets.namespace).GetScale(context.TODO(), target.name, opt)
	case "replicaset", "replicasets":
		return k.clientset.ExtensionsV1beta1().ReplicaSets(k.scaleTargets.namespace).GetScale(context.TODO(), target.name, opt)
	default:
		return nil, fmt.Errorf("unsupported target kind: %v", target.kind)
	}
}

func (k *k8sClient) updateScaleExtensionsV1beta1(target *target, scale *extensionsv1beta1.Scale) (*extensionsv1beta1.Scale, error) {
	switch strings.ToLower(target.kind) {
	case "deployment", "deployments":
		return k.clientset.ExtensionsV1beta1().Deployments(k.scaleTargets.namespace).UpdateScale(context.TODO(), target.name, scale, metav1.UpdateOptions{})
	case "replicaset", "replicasets":
		return k.clientset.ExtensionsV1beta1().ReplicaSets(k.scaleTargets.namespace).UpdateScale(context.TODO(), target.name, scale, metav1.UpdateOptions{})
	default:
		return nil, fmt.Errorf("unsupported target kind: %v", target.kind)
	}
}

func (k *k8sClient) updateReplicasAppsV1(expReplicas int32, target target) (prevReplicas int32, meta metav1.ObjectMeta, err error) {
	req, err := requestForTarget(k.clientset.AppsV1().RESTClient().Get(), &target, k.scaleTargets.namespace)
	if err != nil {
		return 0, metav1.ObjectMeta{}, err
	}

	scale := &autoscalingv1.Scale{}
	if err = req.Do(context.TODO()).Into(scale); err != nil {
		return 0, metav1.ObjectMeta{}, err
	}

	prevReplicas = scale.Spec.Replicas
	meta = scale.ObjectMeta
	if expReplicas != prevReplicas {
		glog.V(0).Infof(
			"Cluster status: SchedulableNodes[%v], TotalNodes[%v], SchedulableCores[%v], TotalCores[%v]",
			k.clusterStatus.SchedulableNodes,
			k.clusterStatus.TotalNodes,
			k.clusterStatus.SchedulableCores,
			k.clusterStatus.TotalCores)
		glog.V(0).Infof("Replicas are not as expected : updating %s/%s from %d to %d",
			target.kind,
			target.name,
			prevReplicas,
			expReplicas)
		scale.Spec.Replicas = expReplicas
		req, err = requestForTarget(k.clientset.AppsV1().RESTClient().Put(), &target, k.scaleTargets.namespace)
		if err != nil {
			return 0, meta, err
		}
		updatedScale := &autoscalingv1.Scale{}
		if err = req.Body(scale).Do(context.TODO()).Into(updatedScale); err != nil {
			return 0, meta, err
		}
		meta = mergeScaleMeta(meta, updatedScale.ObjectMeta)
	}

	return prevReplicas, meta, nil
}

func requestForTarget(req *rest.Request, target *target, namespace string) (*rest.Request, error) {
	var absPath, resource string
	// Support the kinds we allowed scaling via the extensions API group
	// TODO: switch to use the polymorphic scale client once client-go versions are updated
	switch strings.ToLower(target.kind) {
	case "deployment", "deployments":
		absPath = "/apis/apps/v1"
		resource = "deployments"
	case "replicaset", "replicasets":
		absPath = "/apis/apps/v1"
		resource = "replicasets"
	case "statefulset", "statefulsets":
		absPath = "/apis/apps/v1"
		resource = "statefulsets"
	case "replicationcontroller", "replicationcontrollers":
		absPath = "/api/v1"
		resource = "replicationcontrollers"
	default:
		return nil, fmt.Errorf("unsupported target kind: %v", target.kind)
	}

	return req.AbsPath(absPath).Namespace(namespace).Resource(resource).Name(target.name).SubResource("scale"), nil
}
