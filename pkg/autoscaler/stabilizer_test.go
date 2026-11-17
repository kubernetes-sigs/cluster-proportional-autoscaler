/*
Copyright 2026 The Kubernetes Authors All rights reserved.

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

package autoscaler

import (
	"testing"
	"time"
)

func TestScaleDownStabilizer(t *testing.T) {
	base := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	s := newScaleDownStabilizer(30 * time.Second)

	steps := []struct {
		name       string
		offset     time.Duration
		raw        int32
		totalNodes int32
		want       int32
		wantLen    int
	}{
		{name: "initial scale up", offset: 0, raw: 5, totalNodes: 100, want: 5, wantLen: 1},
		{name: "immediate further scale up dominates lower history", offset: 5 * time.Second, raw: 10, totalNodes: 200, want: 10, wantLen: 1},
		{name: "repeated steady-state stays bounded", offset: 8 * time.Second, raw: 10, totalNodes: 200, want: 10, wantLen: 1},
		{name: "scale down held within window", offset: 15 * time.Second, raw: 3, totalNodes: 50, want: 10, wantLen: 2},
		{name: "exact window boundary still holds max", offset: 38 * time.Second, raw: 3, totalNodes: 50, want: 10, wantLen: 2},
		{name: "scales down after peak ages out", offset: 39 * time.Second, raw: 3, totalNodes: 50, want: 3, wantLen: 1},
		{name: "zero nodes with non-zero raw stays stabilized", offset: 45 * time.Second, raw: 2, totalNodes: 0, want: 3, wantLen: 2},
		{name: "non-zero total nodes with zero raw stays stabilized", offset: 47 * time.Second, raw: 0, totalNodes: 3, want: 3, wantLen: 3},
		{name: "zero nodes with zero raw bypasses window and clears history", offset: 50 * time.Second, raw: 0, totalNodes: 0, want: 0, wantLen: 0},
		{name: "post-zero scale up starts fresh without stale history", offset: 55 * time.Second, raw: 1, totalNodes: 1, want: 1, wantLen: 1},
	}

	for _, tc := range steps {
		got := s.stabilize(base.Add(tc.offset), tc.raw, tc.totalNodes)
		if got != tc.want {
			t.Fatalf("%s: stabilize() = %d, want %d", tc.name, got, tc.want)
		}
		if len(s.recommendations) != tc.wantLen {
			t.Fatalf("%s: len(recommendations) = %d, want %d", tc.name, len(s.recommendations), tc.wantLen)
		}
	}
}
