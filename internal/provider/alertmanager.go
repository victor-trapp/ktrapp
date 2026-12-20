package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// If the cluster has an Alertmanager, its alerts are shown together with the
// ones ktrapp works out itself. They have history and tuned thresholds, which
// the rules in package alert don't. Each alert is labelled with its source.

// amQuery is the v2 API filter for what is actually firing at someone.
const amQuery = "active=true&silenced=false&inhibited=false"

// maxAlertBody limits how much of a response is read, in case whatever answers
// isn't Alertmanager.
const maxAlertBody = 8 << 20

type amService struct {
	namespace, name, port string
}

// amRediscover is how long a "no Alertmanager here" answer is trusted.
const amRediscover = 5 * time.Minute

// alertmanager reads alerts through the API server's service proxy, so it uses
// the same credentials and RBAC as everything else.
func (k *Kube) alertmanager(ctx context.Context) []Alert {
	svc := k.amTarget(ctx)
	if svc == nil {
		return nil
	}

	path := fmt.Sprintf("/api/v1/namespaces/%s/services/%s/proxy/api/v2/alerts",
		segment(svc.namespace), segment(svc.name+":"+svc.port))
	req := k.client.CoreV1().RESTClient().Get().AbsPath(path)
	for _, kv := range strings.Split(amQuery, "&") {
		key, val, _ := strings.Cut(kv, "=")
		req = req.Param(key, val)
	}
	body, err := req.DoRaw(ctx)
	if err == nil && len(body) > maxAlertBody {
		err = fmt.Errorf("the answer is too large (%d MiB)", len(body)>>20)
	}
	if err == nil {
		var alerts []Alert
		if alerts, err = ParseAlertmanager(body); err == nil {
			return alerts
		}
	}

	k.shared.mu.Lock()
	switch {
	case apierrors.IsForbidden(err):
		// Normal for a limited account, so it isn't reported.
		k.shared.amDisabled = true
		err = nil
	case apierrors.IsNotFound(err):
		k.shared.am, k.shared.amChecked = nil, time.Time{} // moved or removed: look again
	}
	k.shared.mu.Unlock()
	if err == nil {
		return nil
	}
	// Keep reporting it for as long as it lasts, or the missing alerts would
	// look like no alerts.
	return []Alert{{
		Severity: SeverityWarning, Source: "ktrapp", Rule: "AlertmanagerUnreachable",
		Subject: "alertmanager " + svc.namespace + "/" + svc.name,
		Summary: oneLine(err.Error()),
	}}
}

// amTarget finds an Alertmanager service, at most once per amRediscover.
func (k *Kube) amTarget(ctx context.Context) *amService {
	k.shared.mu.Lock()
	if k.shared.amDisabled || (time.Since(k.shared.amChecked) < amRediscover && k.shared.am == nil) {
		k.shared.mu.Unlock()
		return nil
	}
	if k.shared.am != nil {
		am := k.shared.am
		k.shared.mu.Unlock()
		return am
	}
	k.shared.amChecked = time.Now()
	k.shared.mu.Unlock()

	found := k.findAlertmanager(ctx)

	k.shared.mu.Lock()
	k.shared.am = found
	k.shared.mu.Unlock()
	return found
}

func (k *Kube) findAlertmanager(ctx context.Context) *amService {
	for _, sel := range []string{
		"app.kubernetes.io/name=alertmanager",
		"app=kube-prometheus-stack-alertmanager",
		"app=alertmanager",
	} {
		list, err := k.client.CoreV1().Services("").List(ctx, metav1.ListOptions{LabelSelector: sel})
		if err != nil {
			if isAbsent(err) {
				return nil
			}
			continue
		}
		for _, s := range list.Items {
			// The operator's headless "-operated" service is the last choice,
			// because it goes to every replica.
			if port := amPort(s); port != "" && !strings.HasSuffix(s.Name, "-operated") {
				return &amService{namespace: s.Namespace, name: s.Name, port: port}
			}
		}
		for _, s := range list.Items {
			if port := amPort(s); port != "" {
				return &amService{namespace: s.Namespace, name: s.Name, port: port}
			}
		}
	}
	return nil
}

func amPort(s corev1.Service) string {
	for _, p := range s.Spec.Ports {
		if p.Name == "http-web" || p.Name == "web" || p.Port == 9093 {
			if p.Name != "" {
				return p.Name
			}
			return fmt.Sprint(p.Port)
		}
	}
	return ""
}

// ParseAlertmanager decodes a v2 /alerts response.
func ParseAlertmanager(body []byte) ([]Alert, error) {
	var raw []struct {
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		StartsAt    time.Time         `json:"startsAt"`
		Status      struct {
			State string `json:"state"`
		} `json:"status"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode alertmanager response: %w", err)
	}

	var out []Alert
	for _, a := range raw {
		name := Clean(a.Labels["alertname"])
		// Watchdog always fires to prove the pipeline works, and InfoInhibitor
		// only mutes other alerts.
		if name == "Watchdog" || name == "InfoInhibitor" || a.Status.State == "suppressed" {
			continue
		}

		al := Alert{
			Source: "alertmanager",
			Rule:   name,
			Since:  a.StartsAt,
			Summary: Clean(firstNonEmpty(a.Annotations["summary"], a.Annotations["description"],
				a.Annotations["message"], name)),
		}
		switch strings.ToLower(a.Labels["severity"]) {
		case "critical", "error", "page", "high":
			al.Severity = SeverityCritical
		case "warning", "warn", "medium":
			al.Severity = SeverityWarning
		default:
			al.Severity = SeverityInfo
		}

		ns := Clean(a.Labels["namespace"])
		switch {
		case a.Labels["pod"] != "" && ns != "":
			al.Target = Target{Kind: "pod", Namespace: ns, Name: Clean(a.Labels["pod"])}
			al.Subject = "pod " + ns + "/" + al.Target.Name
		case a.Labels["node"] != "":
			al.Target = Target{Kind: "node", Name: Clean(a.Labels["node"])}
			al.Subject = "node " + al.Target.Name
		case a.Labels["deployment"] != "" && ns != "":
			al.Target = Target{Kind: "deployment", Namespace: ns, Name: Clean(a.Labels["deployment"])}
			al.Subject = "deployment " + ns + "/" + al.Target.Name
		case ns != "":
			al.Subject = "namespace " + ns
		default:
			al.Subject = Clean(firstNonEmpty(a.Labels["instance"], a.Labels["job"], "cluster"))
		}
		out = append(out, al)
	}
	return out, nil
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// Alertmanager reads an Alertmanager by URL, for one that runs outside the
// cluster or behind its own ingress.
type Alertmanager struct {
	base   string
	client *http.Client
}

func NewAlertmanager(raw string) (*Alertmanager, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil {
		return nil, fmt.Errorf("parse alertmanager url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("alertmanager url must be http(s)://host[:port]")
	}
	if u.User != nil {
		// Credentials in the URL would end up in error messages and on screen.
		return nil, errors.New("alertmanager url must not contain credentials")
	}
	return &Alertmanager{
		base: u.String(),
		client: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirects are not followed")
			},
		},
	}, nil
}

func (a *Alertmanager) Name() string {
	if u, err := url.Parse(a.base); err == nil {
		return "alertmanager " + u.Host
	}
	return "alertmanager"
}

func (a *Alertmanager) Fetch(ctx context.Context) Snapshot {
	snap := Snapshot{TakenAt: time.Now()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/api/v2/alerts?"+amQuery, nil)
	if err != nil {
		snap.Errors = append(snap.Errors, &SourceError{Source: "alertmanager", Err: err})
		return snap
	}
	resp, err := a.client.Do(req)
	if err != nil {
		snap.Errors = append(snap.Errors, &SourceError{Source: "alertmanager", Err: err})
		return snap
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		snap.Errors = append(snap.Errors, &SourceError{Source: "alertmanager", Err: fmt.Errorf("unexpected status %s", resp.Status)})
		return snap
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAlertBody))
	if err != nil {
		snap.Errors = append(snap.Errors, &SourceError{Source: "alertmanager", Err: err})
		return snap
	}
	alerts, err := ParseAlertmanager(body)
	if err != nil {
		snap.Errors = append(snap.Errors, err)
	}
	snap.Alerts = alerts
	return snap
}
