package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

type result struct {
	Mode        string   `json:"mode"`
	Namespace   string   `json:"namespace"`
	Iterations  int      `json:"iterations"`
	Concurrency int      `json:"concurrency"`
	Succeeded   int      `json:"succeeded"`
	Failures    int      `json:"failures"`
	ElapsedSec  float64  `json:"elapsed_seconds"`
	Throughput  float64  `json:"successful_creates_per_second"`
	MinMs       float64  `json:"min_ms"`
	MeanMs      float64  `json:"mean_ms"`
	P50Ms       float64  `json:"p50_ms"`
	P90Ms       float64  `json:"p90_ms"`
	P95Ms       float64  `json:"p95_ms"`
	P99Ms       float64  `json:"p99_ms"`
	MaxMs       float64  `json:"max_ms"`
	Errors      []string `json:"errors,omitempty"`
}

func main() {
	var (
		mode        = flag.String("mode", "enabled-new", "baseline, enabled-existing, or enabled-new")
		namespace   = flag.String("namespace", "hydranet-webhook-bench", "pre-created benchmark namespace")
		iterations  = flag.Int("iterations", 100, "number of Pod CREATE requests")
		concurrency = flag.Int("concurrency", 1, "number of concurrent API clients")
		kubeconfig  = flag.String("kubeconfig", os.Getenv("KUBECONFIG"), "kubeconfig path; empty uses in-cluster config")
		prefix      = flag.String("prefix", "hydranet-admission-bench", "Pod name prefix")
	)
	flag.Parse()
	if *iterations < 1 || *concurrency < 1 {
		log.Fatal("iterations and concurrency must be positive")
	}
	if *mode != "baseline" && *mode != "enabled-existing" && *mode != "enabled-new" {
		log.Fatalf("unsupported mode %q", *mode)
	}

	config, err := loadRESTConfig(*kubeconfig)
	if err != nil {
		log.Fatal(err)
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		log.Fatal(err)
	}

	latencies := make([]float64, 0, *iterations)
	created := make([]string, 0, *iterations)
	errMessages := make([]string, 0)
	var resultMu sync.Mutex
	jobs := make(chan int)
	var workers sync.WaitGroup
	started := time.Now()
	for worker := 0; worker < min(*concurrency, *iterations); worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				name := fmt.Sprintf("%s-%s-%s-%05d", *prefix, *mode, uuid.NewString()[:8], index)
				pod := benchmarkPod(name, *mode)
				requestCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				begin := time.Now()
				_, err := clientset.CoreV1().Pods(*namespace).Create(requestCtx, pod, metav1.CreateOptions{})
				elapsed := time.Since(begin).Seconds() * 1000
				cancel()
				resultMu.Lock()
				if err != nil {
					errMessages = append(errMessages, err.Error())
				} else {
					latencies = append(latencies, elapsed)
					created = append(created, name)
				}
				resultMu.Unlock()
			}
		}()
	}
	for i := 0; i < *iterations; i++ {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	elapsed := time.Since(started)

	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cleanupCancel()
	for _, name := range created {
		if err := clientset.CoreV1().Pods(*namespace).Delete(cleanupCtx, name, metav1.DeleteOptions{}); err != nil && !strings.Contains(err.Error(), "not found") {
			errMessages = append(errMessages, "cleanup "+name+": "+err.Error())
		}
	}

	sort.Float64s(latencies)
	output := summarize(*mode, *namespace, *iterations, *concurrency, elapsed, latencies, errMessages)
	if err := json.NewEncoder(os.Stdout).Encode(output); err != nil {
		log.Fatal(err)
	}
}

func loadRESTConfig(path string) (*rest.Config, error) {
	if path == "" {
		config, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("load in-cluster Kubernetes config (or provide --kubeconfig): %w", err)
		}
		return config, nil
	}
	config, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	return config, nil
}

func benchmarkPod(name, mode string) *corev1.Pod {
	labels := map[string]string{"app.kubernetes.io/name": "hydranet-webhook-benchmark"}
	if mode == "enabled-existing" {
		labels["hydranet.io/pod-id"] = uuid.NewString()
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers:    []corev1.Container{{Name: "pause", Image: "registry.k8s.io/pause:3.10", ImagePullPolicy: corev1.PullIfNotPresent}},
		},
	}
}

func summarize(mode, namespace string, iterations, concurrency int, elapsed time.Duration, samples []float64, errors []string) result {
	out := result{
		Mode: mode, Namespace: namespace, Iterations: iterations, Concurrency: concurrency,
		Succeeded: len(samples), Failures: iterations - len(samples),
		ElapsedSec: elapsed.Seconds(), Errors: errors,
	}
	if out.ElapsedSec > 0 {
		out.Throughput = float64(out.Succeeded) / out.ElapsedSec
	}
	if len(samples) == 0 {
		return out
	}
	var sum float64
	for _, sample := range samples {
		sum += sample
	}
	out.MinMs, out.MaxMs = samples[0], samples[len(samples)-1]
	out.MeanMs = sum / float64(len(samples))
	out.P50Ms = percentile(samples, .50)
	out.P90Ms = percentile(samples, .90)
	out.P95Ms = percentile(samples, .95)
	out.P99Ms = percentile(samples, .99)
	return out
}

func percentile(sortedValues []float64, p float64) float64 {
	if len(sortedValues) == 0 {
		return math.NaN()
	}
	index := int(math.Ceil(p*float64(len(sortedValues)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sortedValues) {
		index = len(sortedValues) - 1
	}
	return sortedValues[index]
}
