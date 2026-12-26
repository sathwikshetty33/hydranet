package cilium

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ReleasedLabelsAnnotation keeps the labels that a Pod had before release removed them.
const ReleasedLabelsAnnotation = "hydranet.io/released-labels"

// releaseDelay gives Cilium time to apply the isolation. If the labels change before that, the
// Pod can reach the real services for many seconds more. In this time, clients of the Pod may
// get no answer or one of the deception engine.
const releaseDelay = time.Second

func (c *CiliumIsolator) releaseLater(ctx context.Context, pod *corev1.Pod) {
	time.Sleep(releaseDelay)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := c.release(ctx, pod); err != nil {
		log.Printf("isolator: %s/%s is isolated but still in its Services: %v", pod.Namespace, pod.Name, err)
	}
}

// release takes an isolated Pod out of its ReplicaSet and its Services by removing its
// labels. Kubernetes then starts a new Pod and sends no more requests to the isolated one,
// which keeps running. Only the identity label stays, because the isolation policy needs it.
//
// Pods of a StatefulSet stay, because their replacement would need the same name.
func (c *CiliumIsolator) release(ctx context.Context, pod *corev1.Pod) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &corev1.Pod{}
		if err := c.client.Get(ctx, client.ObjectKeyFromObject(pod), latest); err != nil {
			return client.IgnoreNotFound(err)
		}
		if latest.UID != pod.UID {
			return nil // already another Pod
		}
		if _, done := latest.Annotations[ReleasedLabelsAnnotation]; done {
			return nil
		}
		owner := metav1.GetControllerOf(latest)
		if owner == nil || owner.Kind != "ReplicaSet" {
			log.Printf("isolator: %s/%s stays in its Services, because it has no ReplicaSet to replace it", pod.Namespace, pod.Name)
			return nil
		}
		labels, err := json.Marshal(latest.Labels)
		if err != nil {
			return fmt.Errorf("save the labels: %w", err)
		}
		base := latest.DeepCopy()
		latest.Labels = map[string]string{c.config.PodIdentityLabel: latest.Labels[c.config.PodIdentityLabel]}
		if latest.Annotations == nil {
			latest.Annotations = map[string]string{}
		}
		latest.Annotations[ReleasedLabelsAnnotation] = string(labels)
		if err := c.client.Patch(ctx, latest, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		log.Printf("isolator: released %s/%s, so %s %s replaces it", pod.Namespace, pod.Name, owner.Kind, owner.Name)
		return nil
	})
}
