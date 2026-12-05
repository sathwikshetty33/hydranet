package isolator

import (
	"context"
	corev1 "k8s.io/api/core/v1"
)

type Isolator interface {
	Start(ctx context.Context) error
	Isolate(ctx context.Context, pod *corev1.Pod) error
}
