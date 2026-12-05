// Package pushresult describes per-platform delivery outcomes independently
// of the transport that initiated the push.
package pushresult

import (
	"slices"
	"strings"
)

// Status is the terminal state of one platform target in a logical push.
type Status string

const (
	// StatusSucceeded means the platform accepted the delivery or deletion request.
	StatusSucceeded Status = "succeeded"
	// StatusFailed means the platform target did not accept the request.
	StatusFailed Status = "failed"
	// StatusStored means no push channel was invoked; the message was written
	// to server-side history for a HarmonyOS passive sync.
	StatusStored Status = "stored"
)

// Target is the outcome for one platform. A device_key is unique per platform,
// so one target normally represents one bound device record.
type Target struct {
	Platform string
	Status   Status
}

// Outcome collects target results for one logical push or deletion request.
type Outcome struct {
	Targets []Target
}

// Add records one platform outcome.
func (o *Outcome) Add(platform string, status Status) {
	o.Targets = append(o.Targets, Target{Platform: platform, Status: status})
}

// SortedTargets returns a copy sorted by platform for deterministic user-facing text.
func (o *Outcome) SortedTargets() []Target {
	if o == nil {
		return nil
	}
	out := slices.Clone(o.Targets)
	slices.SortFunc(out, func(a, b Target) int {
		return strings.Compare(a.Platform, b.Platform)
	})
	return out
}

// HasFailed reports whether any target failed.
func (o *Outcome) HasFailed() bool {
	if o == nil {
		return false
	}
	for _, target := range o.Targets {
		if target.Status == StatusFailed {
			return true
		}
	}
	return false
}

// HasSuccessfulWork reports whether any target was delivered/accepted or stored for sync.
func (o *Outcome) HasSuccessfulWork() bool {
	if o == nil {
		return false
	}
	for _, target := range o.Targets {
		if target.Status == StatusSucceeded || target.Status == StatusStored {
			return true
		}
	}
	return false
}
