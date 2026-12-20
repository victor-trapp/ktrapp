package provider

import (
	"fmt"
	"time"
)

// ObjectHealth works out the health of any object from its JSON.
//
// Built-in kinds have their own rules. Everything else is judged by its Ready
// or Available condition, or by status.health for Argo CD. That covers Flux
// Kustomizations, HelmReleases, cert-manager Certificates and External Secrets
// without any code for them.
//
// HealthUnknown means there is nothing to judge by, as with a ConfigMap.
func ObjectHealth(kind string, obj map[string]any) Health {
	spec, status := mapAt(obj, "spec"), mapAt(obj, "status")
	if mapAt(obj, "metadata")["deletionTimestamp"] != nil {
		return HealthWarning
	}

	switch kind {
	case "Pod":
		return podObjectHealth(status)
	case "Deployment", "StatefulSet", "ReplicaSet":
		desired := int64Or(spec["replicas"], 1)
		ready := int64Or(status["readyReplicas"], 0)
		if hasCondition(status, "Progressing", "False", "ProgressDeadlineExceeded") {
			return HealthDown
		}
		return countHealth(desired, ready)
	case "DaemonSet":
		return countHealth(int64Or(status["desiredNumberScheduled"], 0), int64Or(status["numberReady"], 0))
	case "Job":
		switch {
		case conditionStatus(status, "Failed") == "True":
			return HealthDown
		case conditionStatus(status, "Complete") == "True":
			return HealthOK
		case int64Or(status["failed"], 0) > 0:
			return HealthWarning
		default:
			return HealthUnknown
		}
	case "CronJob":
		if b, _ := spec["suspend"].(bool); b {
			return HealthUnknown
		}
		return HealthOK
	case "PersistentVolumeClaim":
		return phaseHealth(str(status["phase"]), map[string]Health{"Bound": HealthOK, "Pending": HealthWarning, "Lost": HealthDown})
	case "PersistentVolume":
		return phaseHealth(str(status["phase"]), map[string]Health{
			"Bound": HealthOK, "Available": HealthOK, "Released": HealthWarning, "Failed": HealthDown, "Pending": HealthWarning})
	case "Namespace":
		return phaseHealth(str(status["phase"]), map[string]Health{"Active": HealthOK, "Terminating": HealthWarning})
	case "Node":
		switch conditionStatus(status, "Ready") {
		case "True":
			if b, _ := spec["unschedulable"].(bool); b {
				return HealthWarning
			}
			return HealthOK
		case "False":
			return HealthDown
		default:
			return HealthWarning
		}
	case "Service":
		if str(spec["type"]) == "LoadBalancer" {
			if ing, _ := mapAt(status, "loadBalancer")["ingress"].([]any); len(ing) == 0 {
				return HealthWarning
			}
		}
		return HealthOK
	}

	// Suspended Flux objects are deliberately idle.
	if b, _ := spec["suspend"].(bool); b {
		return HealthUnknown
	}

	// Argo CD Application.
	if h := mapAt(status, "health"); h != nil {
		switch str(h["status"]) {
		case "Healthy":
			if str(mapAt(status, "sync")["status"]) == "OutOfSync" {
				return HealthWarning
			}
			return HealthOK
		case "Degraded", "Missing":
			return HealthDown
		case "Progressing":
			return HealthWarning
		case "Suspended":
			return HealthUnknown
		}
	}

	for _, ct := range []string{"Ready", "Available"} {
		switch conditionStatus(status, ct) {
		case "True":
			return HealthOK
		case "False":
			return HealthDown
		case "Unknown":
			return HealthWarning
		}
	}
	return HealthUnknown
}

func podObjectHealth(status map[string]any) Health {
	switch str(status["phase"]) {
	case "Succeeded":
		return HealthOK
	case "Failed":
		return HealthDown
	}
	statuses, _ := status["containerStatuses"].([]any)
	ready := 0
	for _, s := range statuses {
		cs, _ := s.(map[string]any)
		if b, _ := cs["ready"].(bool); b {
			ready++
		}
		if w := mapAt(mapAt(cs, "state"), "waiting"); w != nil && IsBadWaiting(str(w["reason"])) {
			return HealthDown
		}
	}
	if str(status["phase"]) == "Pending" {
		return HealthWarning
	}
	if len(statuses) == 0 || ready < len(statuses) {
		return HealthWarning
	}
	return HealthOK
}

func countHealth(desired, ready int64) Health {
	switch {
	case desired == 0:
		return HealthUnknown
	case ready == 0:
		return HealthDown
	case ready < desired:
		return HealthWarning
	default:
		return HealthOK
	}
}

func phaseHealth(phase string, m map[string]Health) Health {
	if h, ok := m[phase]; ok {
		return h
	}
	return HealthUnknown
}

func conditionStatus(status map[string]any, typ string) string {
	conds, _ := status["conditions"].([]any)
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if str(m["type"]) == typ {
			return str(m["status"])
		}
	}
	return ""
}

func hasCondition(status map[string]any, typ, st, reason string) bool {
	conds, _ := status["conditions"].([]any)
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if str(m["type"]) == typ && str(m["status"]) == st && str(m["reason"]) == reason {
			return true
		}
	}
	return false
}

// objectSelector returns the pods an object selects, for drill-down.
func objectSelector(kind string, obj map[string]any) map[string]string {
	spec := mapAt(obj, "spec")
	var raw map[string]any
	switch kind {
	case "Service":
		raw = mapAt(spec, "selector")
	case "Deployment", "ReplicaSet", "StatefulSet", "DaemonSet", "Job":
		raw = mapAt(mapAt(spec, "selector"), "matchLabels")
	default:
		return nil
	}
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[Clean(k)] = Clean(str(v))
	}
	return out
}

func mapAt(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[key].(map[string]any)
	return v
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

func int64Or(v any, def int64) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	default:
		return def
	}
}

// ShortDuration formats ages like kubectl does: "3d4h", "5m10s".
func ShortDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < 10*time.Minute:
		if s := int(d.Seconds()) % 60; s != 0 {
			return fmt.Sprintf("%dm%ds", int(d.Minutes()), s)
		}
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 8*time.Hour:
		if m := int(d.Minutes()) % 60; m != 0 {
			return fmt.Sprintf("%dh%dm", int(d.Hours()), m)
		}
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 8*24*time.Hour:
		if h := int(d.Hours()) % 24; h != 0 {
			return fmt.Sprintf("%dd%dh", int(d.Hours()/24), h)
		}
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d < 2*365*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	default:
		return fmt.Sprintf("%dy", int(d.Hours()/24/365))
	}
}
