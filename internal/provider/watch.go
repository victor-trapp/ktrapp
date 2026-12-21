package provider

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
)

// Live returns a snapshot source for one view and scope. A refresh samples
// the local stream state. Cancel lifetime to stop all its watches. The regular
// Fetch path remains a single bounded read, including for --interval 0.
func (k *Kube) Live(lifetime context.Context, podsOnly bool) Provider {
	c := *k
	c.feed = &kubeFeed{lifetime: lifetime, podsOnly: podsOnly}
	return &c
}

// A feed has one snapshot reader. Only the individual collections are
// concurrently modified by their stream readers.
type kubeFeed struct {
	versionTried                  bool
	version                       string
	lifetime                      context.Context
	podsOnly                      bool
	pods                          collection[Pod]
	nodes                         collection[Node]
	deployments, stateful, daemon collection[Workload]
	events                        collection[Event]
	metricTime                    time.Time
	nodeMetrics, podMetrics       map[string]usage
	metricsAbsent                 bool
	alerts                        []Alert
	nextAlerts                    time.Time
}

type collection[T any] struct {
	mu sync.Mutex
	// Retain only projected UI values, never the original API objects.
	items  []T
	keys   []string
	index  map[string]int
	rv     string
	active bool
	evict  int
	paused bool // list-only RBAC, or no usable resource version
	fault  error
	retry  retryDelay
}

type listObject interface {
	runtime.Object
	metav1.ListInterface
}
type itemObject interface {
	runtime.Object
	metav1.Object
}
type watchFunc func(context.Context, metav1.ListOptions) (watch.Interface, error)

// readCollection takes a consistent first page and watches from that exact
// version. The snapshot always owns its slice: metrics and sorting mutate it.
// A nil lifetime requests a one-shot list without starting any goroutines.
func readCollection[L listObject, O itemObject, T any](ctx, lifetime context.Context, c *collection[T],
	list func(context.Context, metav1.ListOptions) (L, error), stream watchFunc,
	opts metav1.ListOptions, convert func(O) T) ([]T, error) {
	if lifetime == nil {
		result, err := list(ctx, opts)
		if err != nil {
			return nil, err
		}
		out := make([]T, 0, meta.LenList(result))
		err = meta.EachListItem(result, func(obj runtime.Object) error {
			item, ok := obj.(O)
			if !ok {
				return fmt.Errorf("unexpected list item %T", obj)
			}
			out = append(out, convert(item))
			return nil
		})
		return out, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.active && !c.paused && !time.Now().Before(c.retry.next) {
		if c.rv == "" {
			result, err := list(ctx, opts)
			if err == nil {
				n := meta.LenList(result)
				c.evict = 0
				c.index = make(map[string]int, n)
				c.items = make([]T, 0, n)
				c.keys = make([]string, 0, n)
				err = meta.EachListItem(result, func(obj runtime.Object) error {
					item, ok := obj.(O)
					if !ok {
						return fmt.Errorf("unexpected list item %T", obj)
					}
					c.put(objectKey(item), convert(item))
					return nil
				})
				c.rv = result.GetResourceVersion()
			}
			if err != nil {
				c.fault = err
				c.retry.fail(time.Now(), 0)
				c.paused = apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err)
				if c.index != nil {
					return slices.Clone(c.items), nil
				}
				return nil, err
			}
			c.fault = nil
			c.paused = c.rv == "" || c.rv == "0"
		}
		if !c.paused && lifetime.Err() == nil {
			c.active = true
			go watchCollection(lifetime, c, stream, c.rv, convert, int(opts.Limit))
		}
	}
	if c.index == nil {
		return nil, c.fault
	}
	return slices.Clone(c.items), nil
}

func objectKey(o metav1.Object) string { return o.GetNamespace() + "/" + o.GetName() }

func (c *collection[T]) put(key string, v T) {
	if i, ok := c.index[key]; ok {
		c.items[i] = v
		return
	}
	c.index[key] = len(c.items)
	c.keys = append(c.keys, key)
	c.items = append(c.items, v)
}

func (c *collection[T]) remove(key string) {
	i, ok := c.index[key]
	if !ok {
		return
	}
	last := len(c.items) - 1
	c.items[i], c.keys[i] = c.items[last], c.keys[last]
	c.index[c.keys[i]] = i
	delete(c.index, key)
	var zero T
	c.items[last], c.keys[last] = zero, ""
	c.items, c.keys = c.items[:last], c.keys[:last]
}

// An ordinary disconnect resumes from the last applied RV. Only an expired
// version requires a new LIST. A short or broken stream never spins in a loop.
func watchCollection[O itemObject, T any](ctx context.Context, c *collection[T], stream watchFunc, rv string, convert func(O) T, limit int) {
	start := time.Now()
	seconds := int64(300 + rand.IntN(120))
	streamCtx, cancel := context.WithTimeout(ctx, time.Duration(seconds+15)*time.Second)
	defer cancel()
	// Bound the handshake separately. Once connected the watch may
	// legitimately be silent for several minutes.
	handshake := time.AfterFunc(requestTimeout, cancel)
	w, err := stream(streamCtx, metav1.ListOptions{ResourceVersion: rv, AllowWatchBookmarks: true, TimeoutSeconds: &seconds})
	handshake.Stop()
	if err == nil {
		defer w.Stop()
		c.mu.Lock()
		c.fault = nil
		c.mu.Unlock()
		for event := range w.ResultChan() {
			if event.Type == watch.Error {
				err = apierrors.FromObject(event.Object)
				break
			}
			item, ok := event.Object.(O)
			if !ok || item.GetResourceVersion() == "" {
				err = fmt.Errorf("invalid watch payload %T", event.Object)
				break
			}
			c.mu.Lock()
			key := objectKey(item)
			switch event.Type {
			case watch.Added, watch.Modified:
				// The bounded Event window admits new observations without
				// growing indefinitely on a noisy namespace.
				if _, found := c.index[key]; !found && limit > 0 && len(c.items) >= limit {
					c.remove(c.keys[c.evict%limit])
					c.evict = (c.evict + 1) % limit
				}
				c.put(key, convert(item))
			case watch.Deleted:
				c.remove(key)
			case watch.Bookmark:
				// Only the version changed.
			default:
				err = fmt.Errorf("unexpected watch event %s", event.Type)
			}
			if err == nil {
				c.rv = item.GetResourceVersion()
			}
			c.mu.Unlock()
			if err != nil {
				break
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = false
	if ctx.Err() != nil {
		return
	}
	if time.Since(start) >= time.Minute {
		c.retry = retryDelay{}
	}
	if err == nil && time.Since(start) >= time.Duration(seconds-1)*time.Second {
		return // normal server timeout, resume on the next UI tick
	}
	if err == nil {
		err = errors.New("watch disconnected")
	}
	c.fault = err
	if apierrors.IsResourceExpired(err) || apierrors.IsGone(err) {
		c.rv = ""
	}
	c.paused = apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || apierrors.IsMethodNotSupported(err)
	delay, _ := apierrors.SuggestsClientDelay(err)
	c.retry.fail(time.Now(), time.Duration(delay)*time.Second)
}

func (c *collection[T]) stale() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused || c.fault != nil
}

func (f *kubeFeed) stale() bool {
	return f.pods.stale() || f.nodes.stale() || f.deployments.stale() ||
		f.stateful.stale() || f.daemon.stale() || f.events.stale()
}

// WaitForTableChange waits for a real change after a bounded Table LIST.
// Bookmarks and healthy timeout reconnects never force a fresh LIST. On a
// broken stream the UI labels the snapshot and offers explicit refresh.
func (k *Kube) WaitForTableChange(ctx context.Context, res Resource, ns, rv string) error {
	if !res.Namespaced {
		ns = ""
	}
	client := k.metadata.Resource(k.gvr(res)).Namespace(ns)
	for {
		start := time.Now()
		seconds := int64(300 + rand.IntN(120))
		streamCtx, cancel := context.WithTimeout(ctx, time.Duration(seconds+15)*time.Second)
		handshake := time.AfterFunc(requestTimeout, cancel)
		w, err := client.Watch(streamCtx, metav1.ListOptions{ResourceVersion: rv, AllowWatchBookmarks: true, TimeoutSeconds: &seconds})
		handshake.Stop()
		if err != nil {
			cancel()
			return err
		}
		for event := range w.ResultChan() {
			switch event.Type {
			case watch.Bookmark:
				if obj, ok := event.Object.(metav1.Object); ok && obj.GetResourceVersion() != "" {
					rv = obj.GetResourceVersion()
				}
			case watch.Error:
				w.Stop()
				cancel()
				return apierrors.FromObject(event.Object)
			case watch.Added, watch.Modified, watch.Deleted:
				w.Stop()
				cancel()
				return nil
			}
		}
		w.Stop()
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(start) < time.Duration(seconds-1)*time.Second {
			return errors.New("table watch disconnected")
		}
	}
}
