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

import "time"

type replicaRecommendation struct {
	timestamp   time.Time
	recommended int32
}

// scaleDownStabilizer buffers replica recommendations over a sliding time window
// and returns the maximum recommendation in [now - window, now] so scale-ups happen
// immediately while scale-downs wait until higher recommendations age out.
type scaleDownStabilizer struct {
	window          time.Duration
	recommendations []replicaRecommendation
}

func newScaleDownStabilizer(window time.Duration) *scaleDownStabilizer {
	return &scaleDownStabilizer{window: window}
}

func (s *scaleDownStabilizer) reset() {
	s.recommendations = nil
}

func (s *scaleDownStabilizer) stabilize(now time.Time, rawReplicas, totalNodes int32) int32 {
	if totalNodes == 0 && rawReplicas == 0 {
		s.recommendations = nil
		return 0
	}

	cutoff := now.Add(-s.window)
	maxReplicas := rawReplicas
	n := 0
	for _, rec := range s.recommendations {
		if rec.timestamp.Before(cutoff) {
			continue
		}
		// Any earlier sample <= rawReplicas expires no later than now and can never raise the window max.
		if !rec.timestamp.After(now) && rec.recommended <= rawReplicas {
			continue
		}
		s.recommendations[n] = rec
		n++
		if rec.recommended > maxReplicas {
			maxReplicas = rec.recommended
		}
	}
	s.recommendations = append(s.recommendations[:n], replicaRecommendation{
		timestamp:   now,
		recommended: rawReplicas,
	})
	return maxReplicas
}
