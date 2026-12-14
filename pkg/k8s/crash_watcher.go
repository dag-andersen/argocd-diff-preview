package k8s

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CrashWatcherState tracks restart counts and waiting states across polls
// for the container crash watcher. Exported for testability.
type CrashWatcherState struct {
	// RestartCounts tracks the last seen restart count for each pod UID and container.
	RestartCounts map[string]int32
	// CrashLoopReported tracks whether we've already warned about CrashLoopBackOff for a given key
	CrashLoopReported map[string]bool
	WaitingReported   map[string]bool
}

// NewCrashWatcherState creates a new CrashWatcherState with initialized maps.
func NewCrashWatcherState() *CrashWatcherState {
	return &CrashWatcherState{
		RestartCounts:     make(map[string]int32),
		CrashLoopReported: make(map[string]bool),
		WaitingReported:   make(map[string]bool),
	}
}

// CrashEvent represents a single crash event detected by the watcher.
type CrashEvent struct {
	PodName       string
	ContainerName string
	EventType     string // "restart", "crash-loop", or "image-pull"
	Reason        string // waiting reason for "image-pull" events
	PrevRestarts  int32  // only set for "restart" events
	CurrRestarts  int32  // only set for "restart" events
}

// DetectCrashEvents inspects container statuses from a list of pods and returns
// any new crash events (restarts, CrashLoopBackOff, or image pull failures) since the last poll.
// It updates the state in-place so subsequent calls only report new events.
func (s *CrashWatcherState) DetectCrashEvents(pods []corev1.Pod) []CrashEvent {
	var events []CrashEvent

	for _, pod := range pods {
		allStatuses := append(pod.Status.ContainerStatuses, pod.Status.InitContainerStatuses...)
		for _, cs := range allStatuses {
			key := fmt.Sprintf("%s/%s/%s", pod.Name, pod.UID, cs.Name)

			prevCount, seen := s.RestartCounts[key]
			s.RestartCounts[key] = cs.RestartCount

			if seen && cs.RestartCount > prevCount {
				events = append(events, CrashEvent{
					PodName:       pod.Name,
					ContainerName: cs.Name,
					EventType:     "restart",
					PrevRestarts:  prevCount,
					CurrRestarts:  cs.RestartCount,
				})
				// Reset CrashLoopBackOff tracking so we report it again if it recurs after a restart
				s.CrashLoopReported[key] = false
			}

			waitingReason := ""
			if cs.State.Waiting != nil {
				waitingReason = cs.State.Waiting.Reason
			}
			if waitingReason == "ImagePullBackOff" || waitingReason == "ErrImagePull" {
				if !s.WaitingReported[key] {
					events = append(events, CrashEvent{
						PodName:       pod.Name,
						ContainerName: cs.Name,
						EventType:     "image-pull",
						Reason:        waitingReason,
					})
					s.WaitingReported[key] = true
				}
			} else {
				s.WaitingReported[key] = false
			}

			// Check for CrashLoopBackOff
			if cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff" {
				if !s.CrashLoopReported[key] {
					events = append(events, CrashEvent{
						PodName:       pod.Name,
						ContainerName: cs.Name,
						EventType:     "crash-loop",
					})
					s.CrashLoopReported[key] = true
				}
			} else {
				// Container is no longer in CrashLoopBackOff, reset so we can detect it again
				s.CrashLoopReported[key] = false
			}
		}
	}

	return events
}

// redisImagePullHint explains how to work around a Redis image that cannot be pulled.
// The chart pulls Redis from ECR Public, which rate limits anonymous pulls from shared runners.
const redisImagePullHint = "💡 If this problem continues to occur, the registry may be rate limiting anonymous pulls. " +
	"You can override the Redis image repository (redis.image.repository) in the Argo CD Helm chart values. " +
	"See the documentation for customizing the Argo CD installation: " +
	"https://dag-andersen.github.io/argocd-diff-preview/getting-started/custom-argo-cd-installation/"

// ImagePullHint returns a hint to log after an image pull failure of the given container,
// or an empty string when there is no specific advice for it.
func ImagePullHint(containerName string) string {
	if containerName == "redis" {
		return redisImagePullHint
	}
	return ""
}

// WatchForContainerRestarts starts a background goroutine that monitors pods matching
// the given label selector for container restarts. It logs a warning whenever a
// container's restart count increases or when a container enters CrashLoopBackOff.
// Close the returned channel to stop watching. The returned function reports
// whether any completed poll detected a restart.
func (c *Client) WatchForContainerRestarts(namespace, labelSelector string, pollInterval time.Duration) (chan struct{}, func() bool) {
	stopChan := make(chan struct{})
	var restartDetected atomic.Bool

	go func() {
		clientset, err := kubernetes.NewForConfig(c.config)
		if err != nil {
			log.Error().Err(err).Msg("Failed to create clientset for crash watcher")
			return
		}

		state := NewCrashWatcherState()

		// pollOnce lists pods and processes crash events, logging any warnings.
		pollOnce := func() {
			pods, err := clientset.CoreV1().Pods(namespace).List(
				context.Background(),
				metav1.ListOptions{LabelSelector: labelSelector},
			)
			if err != nil {
				log.Debug().Err(err).Msg("Crash watcher: failed to list pods")
				return
			}

			events := state.DetectCrashEvents(pods.Items)
			for _, event := range events {
				switch event.EventType {
				case "restart":
					restartDetected.Store(true)
					log.Warn().Msgf(
						"🚨🚨🚨🚨🚨 Container '%s' in pod '%s' has restarted (restarts: %d -> %d). This may cause rendering failures or timeouts.",
						event.ContainerName, event.PodName, event.PrevRestarts, event.CurrRestarts,
					)
				case "crash-loop":
					log.Warn().Msgf(
						"🚨🚨🚨🚨🚨 Container '%s' in pod '%s' is in CrashLoopBackOff. ArgoCD may not be functioning correctly.",
						event.ContainerName, event.PodName,
					)
				case "image-pull":
					log.Error().Msgf(
						"🚨🚨🚨🚨🚨 Container '%s' in pod '%s' is waiting with %s. The image cannot be pulled and ArgoCD may not be functioning correctly.",
						event.ContainerName, event.PodName, event.Reason,
					)
					if hint := ImagePullHint(event.ContainerName); hint != "" {
						log.Info().Msg(hint)
					}
				}
			}
		}

		// Poll immediately to establish baseline restart counts before the first tick
		pollOnce()

		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()

		for {
			select {
			case <-stopChan:
				return
			case <-ticker.C:
				pollOnce()
			}
		}
	}()

	return stopChan, restartDetected.Load
}
