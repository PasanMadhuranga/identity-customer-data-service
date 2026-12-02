/*
 * Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
 *
 * Choreo Labs licenses this file to you under the Apache License,
 * Version 2.0 (the "License"); you may not use this file except
 * in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on an
 * "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
 * KIND, either express or implied.  See the License for the
 * specific language governing permissions and limitations
 * under the License.
 */

package model

import "testing"

// TestShouldReconsider covers the judgement that decides whether an administrator sees a
// pair they already dismissed. Getting it wrong in one direction makes the review queue a
// treadmill; in the other it buries genuinely new evidence.
func TestShouldReconsider(t *testing.T) {
	const agreementThreshold = 0.75

	rejected := Rejection{
		OtherProfileID: "other",
		MatchScore:     0.80,
		ScoreBreakdown: map[string]float64{
			"identity_attributes.email": 0.80,
			"traits.name":               0.20,
		},
	}

	tests := []struct {
		name         string
		newScore     float64
		newBreakdown map[string]float64
		want         bool
	}{
		{
			// The case the whole design exists for: an unrelated edit nudges nothing that
			// matters, and the administrator must not be asked again.
			name:     "same evidence",
			newScore: 0.80,
			newBreakdown: map[string]float64{
				"identity_attributes.email": 0.80,
				"traits.name":               0.20,
			},
			want: false,
		},
		{
			name:     "score drifts up slightly",
			newScore: 0.83,
			newBreakdown: map[string]float64{
				"identity_attributes.email": 0.83,
				"traits.name":               0.20,
			},
			want: false,
		},
		{
			name:     "score materially higher",
			newScore: 0.88,
			newBreakdown: map[string]float64{
				"identity_attributes.email": 0.88,
				"traits.name":               0.20,
			},
			want: true,
		},
		{
			// A rule agrees that did not before. The overall score need not move, because
			// the waterfall's primary signal is unchanged — but this is corroboration the
			// administrator never saw.
			name:     "a rule newly agrees without moving the score",
			newScore: 0.80,
			newBreakdown: map[string]float64{
				"identity_attributes.email": 0.80,
				"traits.name":               0.95,
			},
			want: true,
		},
		{
			name:     "an attribute appears that was not compared before",
			newScore: 0.80,
			newBreakdown: map[string]float64{
				"identity_attributes.email": 0.80,
				"traits.name":               0.20,
				"identity_attributes.nic":   1.00,
			},
			want: true,
		},
		{
			name:     "a new attribute appears but does not agree",
			newScore: 0.80,
			newBreakdown: map[string]float64{
				"identity_attributes.email": 0.80,
				"traits.name":               0.20,
				"traits.city":               0.40,
			},
			want: false,
		},
		{
			name:     "score falls",
			newScore: 0.60,
			newBreakdown: map[string]float64{
				"identity_attributes.email": 0.60,
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rejected.ShouldReconsider(tt.newScore, tt.newBreakdown, agreementThreshold); got != tt.want {
				t.Errorf("ShouldReconsider = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestShouldReconsiderWithoutStoredEvidence covers a rejection recorded before the evidence
// was retained: its score reads as zero, so any real match clears the margin and the pair is
// proposed once more rather than being suppressed forever on a decision nothing can explain.
func TestShouldReconsiderWithoutStoredEvidence(t *testing.T) {
	bare := Rejection{OtherProfileID: "other"}

	if !bare.ShouldReconsider(0.80, map[string]float64{"identity_attributes.email": 0.80}, 0.75) {
		t.Error("a rejection with no recorded evidence should not suppress a real match indefinitely")
	}
	if bare.ShouldReconsider(0.0, map[string]float64{}, 0.75) {
		t.Error("no evidence either side should not reopen the pair")
	}
}

// TestNewlyAgreeing names the rules that brought a rejected pair back, which is what a
// reviewer is told changed since they last saw it.
func TestNewlyAgreeing(t *testing.T) {
	rejected := Rejection{
		MatchScore: 1.0,
		ScoreBreakdown: map[string]float64{
			"identity_attributes.email": 0.0,
			"identity_attributes.name":  1.0,
		},
	}

	got := rejected.NewlyAgreeing(map[string]float64{
		"identity_attributes.email":  1.0,
		"identity_attributes.name":   1.0,
		"identity_attributes.mobile": 1.0,
		"identity_attributes.city":   0.4,
	}, 0.75)

	want := []string{"identity_attributes.email", "identity_attributes.mobile"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("NewlyAgreeing = %v, want %v: the name already agreed and the city does not", got, want)
	}

	// The similarity cannot rise above 1.0, so for a pair rejected at 1.0 only a newly
	// agreeing rule can bring it back.
	if rejected.ShouldReconsider(1.0, rejected.ScoreBreakdown, 0.75) {
		t.Error("a pair rejected at full similarity came back on the same evidence")
	}
}

// TestCombine covers two rejections that now name the same pair of masters. The administrator
// turned the pair down on both, so neither one's evidence can count as new.
func TestCombine(t *testing.T) {
	byName := Rejection{OtherProfileID: "x", MatchScore: 0.8,
		ScoreBreakdown: map[string]float64{"traits.name": 1.0, "traits.email": 0.0}}
	byPhone := Rejection{MatchScore: 0.9,
		ScoreBreakdown: map[string]float64{"traits.phone": 1.0, "traits.email": 0.2}}

	combined := byName.Combine(byPhone)

	if combined.OtherProfileID != "x" || combined.MatchScore != 0.9 {
		t.Errorf("Combine = %+v, want the other profile x and the stronger score 0.9", combined)
	}
	want := map[string]float64{"traits.name": 1.0, "traits.phone": 1.0, "traits.email": 0.2}
	for property, score := range want {
		if combined.ScoreBreakdown[property] != score {
			t.Errorf("rule %s = %v, want %v: each rule keeps its strongest score", property,
				combined.ScoreBreakdown[property], score)
		}
	}
	// A name match was already seen on one rejection, so it is not new evidence for the pair.
	if combined.ShouldReconsider(0.9, map[string]float64{"traits.name": 1.0, "traits.phone": 1.0}, 0.75) {
		t.Error("evidence the administrator saw on one of the two rejections reopened the pair")
	}

	if legacy := (Rejection{}).Combine(Rejection{}); legacy.ScoreBreakdown != nil {
		t.Errorf("two rejections without evidence combined into %v, want none", legacy.ScoreBreakdown)
	}
}
