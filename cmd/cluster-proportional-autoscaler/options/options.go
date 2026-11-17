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

// Package options contains flags for initializing an autoscaler.
package options

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/golang/glog"
	"github.com/spf13/pflag"
)

// Matches k8s.io/client-go/tools/leaderelection.JitterFactor without pulling
// client-go into the options package.
const leaderElectJitterFactor = 1.2

// AutoScalerConfig configures and runs an autoscaler server
type AutoScalerConfig struct {
	Target                              string
	ConfigMap                           string
	Namespace                           string
	DefaultParams                       configMapData
	PollPeriodSeconds                   int
	PrintVer                            bool
	NodeLabels                          string
	ScaleOptimizedMode                  bool
	MaxSyncFailures                     int
	KubeConfig                          string
	HealthzBindAddress                  string
	HealthzPort                         int
	LeaderElect                         bool
	LeaderElectResourceName             string
	LeaderElectResourceNamespace        string
	LeaderElectLeaseDuration            time.Duration
	LeaderElectRenewDeadline            time.Duration
	LeaderElectRetryPeriod              time.Duration
	ScaleDownStabilizationWindowSeconds int
}

// NewAutoScalerConfig returns a Autoscaler config
func NewAutoScalerConfig() *AutoScalerConfig {
	return &AutoScalerConfig{
		Namespace:                os.Getenv("MY_POD_NAMESPACE"),
		PollPeriodSeconds:        10,
		PrintVer:                 false,
		HealthzPort:              8080,
		LeaderElectLeaseDuration: 15 * time.Second,
		LeaderElectRenewDeadline: 10 * time.Second,
		LeaderElectRetryPeriod:   2 * time.Second,
	}
}

// ValidateFlags validates whether flags are set up correctly
func (c *AutoScalerConfig) ValidateFlags() error {
	var errorsFound bool
	c.Target = strings.ToLower(c.Target)
	if !isTargetFormatValid(c.Target) {
		errorsFound = true
	}
	if c.ConfigMap == "" {
		errorsFound = true
		glog.Errorf("--configmap parameter cannot be empty")
	}
	if c.Namespace == "" {
		errorsFound = true
		glog.Errorf("--namespace parameter not set and failed to fallback")
	}
	if c.PollPeriodSeconds < 1 {
		errorsFound = true
		glog.Errorf("--poll-period-seconds cannot be less than 1")
	}
	if c.HealthzPort < 0 || c.HealthzPort > 65535 {
		errorsFound = true
		glog.Errorf("--healthz-port must be between 0 and 65535 (got %d)", c.HealthzPort)
	}
	if c.HealthzBindAddress != "" && net.ParseIP(c.HealthzBindAddress) == nil {
		errorsFound = true
		glog.Errorf("--healthz-bind-address must be a valid IP address (got %q)", c.HealthzBindAddress)
	}
	if c.LeaderElect {
		c.LeaderElectResourceName = strings.TrimSpace(c.LeaderElectResourceName)
		if c.LeaderElectResourceName == "" {
			c.LeaderElectResourceName = strings.TrimSpace(c.ConfigMap)
		}
		c.LeaderElectResourceNamespace = strings.TrimSpace(c.LeaderElectResourceNamespace)
		if c.LeaderElectResourceNamespace == "" {
			c.LeaderElectResourceNamespace = strings.TrimSpace(c.Namespace)
		}
		if c.LeaderElectLeaseDuration < time.Second {
			errorsFound = true
			glog.Errorf("--leader-elect-lease-duration (%v) must be at least 1s", c.LeaderElectLeaseDuration)
		}
		if c.LeaderElectRenewDeadline <= 0 || c.LeaderElectRetryPeriod <= 0 {
			errorsFound = true
			glog.Errorf("--leader-elect-renew-deadline and --leader-elect-retry-period must be positive")
		} else if c.LeaderElectLeaseDuration <= c.LeaderElectRenewDeadline {
			errorsFound = true
			glog.Errorf("--leader-elect-lease-duration (%v) must be greater than --leader-elect-renew-deadline (%v)",
				c.LeaderElectLeaseDuration, c.LeaderElectRenewDeadline)
		} else if float64(c.LeaderElectRenewDeadline) <= leaderElectJitterFactor*float64(c.LeaderElectRetryPeriod) {
			errorsFound = true
			glog.Errorf("--leader-elect-renew-deadline (%v) must be greater than %.1f * --leader-elect-retry-period (%v)",
				c.LeaderElectRenewDeadline, leaderElectJitterFactor, c.LeaderElectRetryPeriod)
		}
	}
	if c.ScaleDownStabilizationWindowSeconds < 0 {
		errorsFound = true
		glog.Errorf("--scale-down-stabilization-window-seconds cannot be negative (got %d)", c.ScaleDownStabilizationWindowSeconds)
	}

	// Log all sanity check errors before returning a single error string
	if errorsFound {
		return fmt.Errorf("failed to validate all input parameters")
	}
	return nil
}

func isTargetFormatValid(target string) bool {
	if target == "" {
		glog.Errorf("--target parameter cannot be empty")
		return false
	}

	for _, target := range strings.Split(target, ",") {
		target := strings.TrimSpace(target)

		if !strings.HasPrefix(target, "deployment/") &&
			!strings.HasPrefix(target, "replicationcontroller/") &&
			!strings.HasPrefix(target, "replicaset/") {
			glog.Errorf("Target format error. Please use 'deployment/*,replicationcontroller/*,replicaset/*' (not case sensitive, comma delimiter supported).")
			return false
		}
	}

	return true
}

type configMapData map[string]string

func (c *configMapData) Set(raw string) error {
	var rawData map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &rawData); err != nil {
		return err
	}
	*c = make(map[string]string)
	for key, param := range rawData {
		marshaled, err := json.Marshal(param)
		if err != nil {
			return err
		}
		(*c)[key] = string(marshaled)
	}
	return nil
}

func (c *configMapData) String() string {
	return fmt.Sprintf("%v", *c)
}

func (c *configMapData) Type() string {
	return "configMapData"
}

// AddFlags adds flags for a specific AutoScaler to the specified FlagSet
func (c *AutoScalerConfig) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&c.Target, "target", c.Target, "Target to scale. In format: 'deployment/*,replicationcontroller/*,replicaset/*' (not case sensitive, comma delimiter supported).")
	fs.StringVar(&c.ConfigMap, "configmap", c.ConfigMap, "ConfigMap containing our scaling parameters.")
	fs.StringVar(&c.Namespace, "namespace", c.Namespace, "Namespace for all operations, fallback to the namespace of this autoscaler(through MY_POD_NAMESPACE env) if not specified.")
	fs.IntVar(&c.PollPeriodSeconds, "poll-period-seconds", c.PollPeriodSeconds, "The time, in seconds, to check cluster status and perform autoscale.")
	fs.BoolVar(&c.PrintVer, "version", c.PrintVer, "Print the version and exit.")
	fs.Var(&c.DefaultParams, "default-params", "Default parameters(JSON format) for auto-scaling. Will create/re-create a ConfigMap with this default params if ConfigMap is not present.")
	fs.StringVar(&c.NodeLabels, "nodelabels", c.NodeLabels, "NodeLabels for filtering search of nodes and its cpus by LabelSelectors. Input format is a comma separated list of keyN=valueN LabelSelectors. Usage example: --nodelabels=label1=value1,label2=value2.")
	fs.BoolVar(&c.ScaleOptimizedMode, "scale-optimized-mode", c.ScaleOptimizedMode, "Stream node LIST (resourceVersion=0) and WATCH protobuf responses keeping only {unschedulable, ready, milliCPU} per node instead of a Node informer cache, reducing memory usage on large clusters.")
	fs.IntVar(&c.MaxSyncFailures, "max-sync-failures", c.MaxSyncFailures, "Number of consecutive polling failures before exiting. Default value of 0 will allow for unlimited retries.")
	fs.StringVar(&c.KubeConfig, "kubeconfig", c.KubeConfig, "Path to the kubeconfig file.")
	fs.StringVar(&c.HealthzBindAddress, "healthz-bind-address", c.HealthzBindAddress, "IP address for the /healthz and /last-poll HTTP endpoints (empty binds all interfaces).")
	fs.IntVar(&c.HealthzPort, "healthz-port", c.HealthzPort, "Port for the /healthz and /last-poll HTTP endpoints (set to 0 to disable).")
	fs.BoolVar(&c.LeaderElect, "leader-elect", c.LeaderElect, "Enable Lease-based leader election (coordination.k8s.io/v1) so standby replicas remain idle without starting informers or polling.")
	fs.StringVar(&c.LeaderElectResourceName, "leader-elect-resource-name", c.LeaderElectResourceName, "Name of the Lease object used for leader election (defaults to --configmap).")
	fs.StringVar(&c.LeaderElectResourceNamespace, "leader-elect-resource-namespace", c.LeaderElectResourceNamespace, "Namespace of the Lease object used for leader election (defaults to --namespace).")
	fs.DurationVar(&c.LeaderElectLeaseDuration, "leader-elect-lease-duration", c.LeaderElectLeaseDuration, "Duration that non-leader candidates will wait before forcing acquisition of the leader lease.")
	fs.DurationVar(&c.LeaderElectRenewDeadline, "leader-elect-renew-deadline", c.LeaderElectRenewDeadline, "Duration that the acting leader will retry refreshing leadership before giving up.")
	fs.DurationVar(&c.LeaderElectRetryPeriod, "leader-elect-retry-period", c.LeaderElectRetryPeriod, "Duration the LeaderElector clients should wait between tries of actions.")
	fs.IntVar(&c.ScaleDownStabilizationWindowSeconds, "scale-down-stabilization-window-seconds", c.ScaleDownStabilizationWindowSeconds, "Sliding window duration in seconds to stabilize scale-down recommendations (0 disables stabilization). Scales to 0 immediately when there are 0 nodes and the recommended replica count is 0.")
}
