package cilium

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestRelease(t *testing.T) {
	for _, kind := range []string{"ReplicaSet", "StatefulSet", ""} {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web", UID: "1", Labels: map[string]string{"app": "web", DefaultPodIdentityLabel: "id"}}}
		if kind != "" {
			yes := true
			pod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: "web", UID: "2", Controller: &yes}}
		}
		c := &CiliumIsolator{client: fake.NewClientBuilder().WithObjects(pod).Build(), config: Config{PodIdentityLabel: DefaultPodIdentityLabel}}
		for range 2 { // the second time changes nothing
			if err := c.release(context.Background(), pod); err != nil {
				t.Fatal(err)
			}
		}
		got := &corev1.Pod{}
		if err := c.client.Get(context.Background(), client.ObjectKeyFromObject(pod), got); err != nil {
			t.Fatal(err)
		}
		_, inService := got.Labels["app"]
		if inService != (kind != "ReplicaSet") || got.Labels[DefaultPodIdentityLabel] != "id" {
			t.Errorf("%q: labels %v", kind, got.Labels)
		}
		if saved := got.Annotations[ReleasedLabelsAnnotation]; strings.Contains(saved, `"app":"web"`) == inService {
			t.Errorf("%q: saved labels %q", kind, saved)
		}
	}
}
