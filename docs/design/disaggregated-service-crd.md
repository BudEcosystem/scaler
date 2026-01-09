# DisaggregatedService CRD Design

## Overview

`DisaggregatedService` is a Kubernetes CRD for managing multi-role inference workloads where different phases of the inference pipeline run on separate pods with heterogeneous resource requirements.

**Use Cases:**
- **Embedding**: Router (CPU) + Tokenizer (CPU) + Inference (GPU)
- **LLM P/D**: Prefill (GPU) + Decode (GPU) with different TP configurations
- **RAG Pipeline**: Encode + Retrieve + Generate

## Architecture

```
┌─────────────────────────────────────────────────────────────────────┐
│                     DisaggregatedService                            │
│  metadata:                                                          │
│    name: embedding-pipeline                                         │
│  spec:                                                              │
│    serviceType: Embedding | LLM | Custom                            │
│    roles: [...]                                                     │
│    routing: {...}                                                   │
│    coordination: {...}                                              │
└─────────────────────────────────────────────────────────────────────┘
                                │
                ┌───────────────┼───────────────┐
                ▼               ▼               ▼
        ┌─────────────┐  ┌─────────────┐  ┌─────────────┐
        │  RoleSet:   │  │  RoleSet:   │  │  RoleSet:   │
        │  router     │  │  tokenizer  │  │  inference  │
        │             │  │             │  │             │
        │ replicas: 2 │  │ replicas: 4 │  │ replicas: 2 │
        │ template:   │  │ template:   │  │ template:   │
        │   {...}     │  │   {...}     │  │   {...}     │
        └─────────────┘  └─────────────┘  └─────────────┘
                │               │               │
                ▼               ▼               ▼
            ┌───────┐      ┌───────┐       ┌───────┐
            │ Pods  │      │ Pods  │       │ Pods  │
            └───────┘      └───────┘       └───────┘
```

## CRD Types

### DisaggregatedService

```go
// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.totalReplicas,statuspath=.status.totalReplicas,selectorpath=.status.selector
// +kubebuilder:resource:shortName=ds
// +kubebuilder:printcolumn:name="TYPE",type="string",JSONPath=".spec.serviceType"
// +kubebuilder:printcolumn:name="ROLES",type="integer",JSONPath=".status.roleCount"
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"

// DisaggregatedService manages multi-role inference workloads
type DisaggregatedService struct {
    metav1.TypeMeta   `json:",inline"`
    metav1.ObjectMeta `json:"metadata,omitempty"`

    Spec   DisaggregatedServiceSpec   `json:"spec,omitempty"`
    Status DisaggregatedServiceStatus `json:"status,omitempty"`
}

// DisaggregatedServiceSpec defines the desired state
type DisaggregatedServiceSpec struct {
    // ServiceType categorizes the disaggregation pattern
    // +kubebuilder:validation:Enum={Embedding,LLM,Custom}
    ServiceType ServiceType `json:"serviceType"`

    // Roles defines the components of the disaggregated service
    // +kubebuilder:validation:MinItems=2
    Roles []RoleSpec `json:"roles"`

    // Routing configures how requests flow between roles
    // +optional
    Routing *RoutingConfig `json:"routing,omitempty"`

    // Coordination configures cross-role behavior
    // +optional
    Coordination *CoordinationConfig `json:"coordination,omitempty"`

    // UpdateStrategy configures how updates are rolled out
    // +optional
    UpdateStrategy *UpdateStrategyConfig `json:"updateStrategy,omitempty"`

    // ServiceAccountName for all pods in this service
    // +optional
    ServiceAccountName string `json:"serviceAccountName,omitempty"`
}

type ServiceType string

const (
    ServiceTypeEmbedding ServiceType = "Embedding"
    ServiceTypeLLM       ServiceType = "LLM"
    ServiceTypeCustom    ServiceType = "Custom"
)
```

### RoleSpec

```go
// RoleSpec defines a single role in the disaggregated service
type RoleSpec struct {
    // Name uniquely identifies this role within the service
    // For Embedding: "router", "tokenizer", "inference"
    // For LLM: "prefill", "decode"
    // +kubebuilder:validation:Required
    // +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
    Name string `json:"name"`

    // RoleType categorizes this role's function
    // +kubebuilder:validation:Enum={Router,Tokenizer,Inference,Prefill,Decode,Custom}
    RoleType RoleType `json:"roleType"`

    // Replicas is the desired number of pods for this role
    // +kubebuilder:validation:Minimum=0
    // +kubebuilder:default=1
    Replicas *int32 `json:"replicas,omitempty"`

    // MinReplicas for autoscaling (used by BudAIScaler)
    // +optional
    // +kubebuilder:validation:Minimum=0
    MinReplicas *int32 `json:"minReplicas,omitempty"`

    // MaxReplicas for autoscaling (used by BudAIScaler)
    // +optional
    // +kubebuilder:validation:Minimum=1
    MaxReplicas *int32 `json:"maxReplicas,omitempty"`

    // Template is the pod template for this role
    // +kubebuilder:validation:Required
    Template corev1.PodTemplateSpec `json:"template"`

    // Service configures the Kubernetes Service for this role
    // +optional
    Service *RoleServiceConfig `json:"service,omitempty"`

    // ScalingConfig role-specific scaling hints
    // +optional
    ScalingConfig *RoleScalingConfig `json:"scalingConfig,omitempty"`

    // DependsOn lists roles that must be ready before this role starts
    // +optional
    DependsOn []string `json:"dependsOn,omitempty"`

    // UpdateStrategy for this specific role (overrides service-level)
    // +optional
    UpdateStrategy *RoleUpdateStrategy `json:"updateStrategy,omitempty"`
}

type RoleType string

const (
    // Embedding pipeline roles
    RoleTypeRouter    RoleType = "Router"
    RoleTypeTokenizer RoleType = "Tokenizer"
    RoleTypeInference RoleType = "Inference"

    // LLM P/D roles
    RoleTypePrefill RoleType = "Prefill"
    RoleTypeDecode  RoleType = "Decode"

    // Generic
    RoleTypeCustom RoleType = "Custom"
)

// RoleServiceConfig configures the K8s Service for a role
type RoleServiceConfig struct {
    // Type of service: ClusterIP, Headless, LoadBalancer
    // +kubebuilder:validation:Enum={ClusterIP,Headless,LoadBalancer,NodePort}
    // +kubebuilder:default=ClusterIP
    Type string `json:"type,omitempty"`

    // Ports exposed by this service
    Ports []corev1.ServicePort `json:"ports,omitempty"`

    // Headless creates a headless service for DNS-based discovery
    // Used for gRPC load balancing
    // +optional
    Headless bool `json:"headless,omitempty"`
}

// RoleScalingConfig provides hints for autoscaling this role
type RoleScalingConfig struct {
    // MetricsPort where this role exposes metrics
    // +optional
    MetricsPort int32 `json:"metricsPort,omitempty"`

    // MetricsPath for Prometheus scraping
    // +optional
    // +kubebuilder:default="/metrics"
    MetricsPath string `json:"metricsPath,omitempty"`

    // PrimaryMetric is the main metric to use for scaling
    // +optional
    PrimaryMetric string `json:"primaryMetric,omitempty"`

    // TargetUtilization is the target value for the primary metric
    // +optional
    TargetUtilization string `json:"targetUtilization,omitempty"`

    // ScaleToZero allows this role to scale to zero
    // +optional
    // +kubebuilder:default=false
    ScaleToZero bool `json:"scaleToZero,omitempty"`

    // ColdStartDuration is the expected time for a pod to become ready
    // Used for proactive scaling decisions
    // +optional
    ColdStartDuration *metav1.Duration `json:"coldStartDuration,omitempty"`
}

// RoleUpdateStrategy configures how a role is updated
type RoleUpdateStrategy struct {
    // Type of update strategy
    // +kubebuilder:validation:Enum={RollingUpdate,InPlace,Recreate}
    // +kubebuilder:default=RollingUpdate
    Type string `json:"type,omitempty"`

    // RollingUpdate configuration
    // +optional
    RollingUpdate *RollingUpdateConfig `json:"rollingUpdate,omitempty"`
}

type RollingUpdateConfig struct {
    // MaxUnavailable during rolling update
    // +optional
    MaxUnavailable *intstr.IntOrString `json:"maxUnavailable,omitempty"`

    // MaxSurge during rolling update
    // +optional
    MaxSurge *intstr.IntOrString `json:"maxSurge,omitempty"`
}
```

### RoutingConfig

```go
// RoutingConfig defines how requests flow between roles
type RoutingConfig struct {
    // Mode defines the routing pattern
    // +kubebuilder:validation:Enum={Sequential,Parallel,Custom}
    // +kubebuilder:default=Sequential
    Mode RoutingMode `json:"mode,omitempty"`

    // EntryPoint is the role that receives external requests
    // +optional
    EntryPoint string `json:"entryPoint,omitempty"`

    // Pipeline defines the order of role execution for Sequential mode
    // +optional
    Pipeline []string `json:"pipeline,omitempty"`

    // LoadBalancing configures inter-role load balancing
    // +optional
    LoadBalancing *LoadBalancingConfig `json:"loadBalancing,omitempty"`
}

type RoutingMode string

const (
    RoutingModeSequential RoutingMode = "Sequential"
    RoutingModeParallel   RoutingMode = "Parallel"
    RoutingModeCustom     RoutingMode = "Custom"
)

type LoadBalancingConfig struct {
    // Strategy for load balancing
    // +kubebuilder:validation:Enum={RoundRobin,LeastConnections,Random,PrefixAware}
    // +kubebuilder:default=RoundRobin
    Strategy string `json:"strategy,omitempty"`

    // DNSBased uses DNS for service discovery (for gRPC)
    // +optional
    DNSBased bool `json:"dnsBased,omitempty"`
}
```

### CoordinationConfig

```go
// CoordinationConfig defines cross-role coordination behavior
type CoordinationConfig struct {
    // ScalingOrder defines the order in which roles should scale
    // +optional
    ScalingOrder *ScalingOrderConfig `json:"scalingOrder,omitempty"`

    // RatioEnforcement ensures roles maintain specific ratios
    // +optional
    RatioEnforcement *RatioEnforcementConfig `json:"ratioEnforcement,omitempty"`

    // BackpressureHandling configures how to handle backpressure
    // +optional
    BackpressureHandling *BackpressureConfig `json:"backpressureHandling,omitempty"`

    // HealthAggregation configures how role health affects service health
    // +optional
    HealthAggregation *HealthAggregationConfig `json:"healthAggregation,omitempty"`
}

type ScalingOrderConfig struct {
    // ScaleUp defines the order for scaling up
    // Roles earlier in the list scale first
    // +optional
    ScaleUp []string `json:"scaleUp,omitempty"`

    // ScaleDown defines the order for scaling down
    // Roles earlier in the list scale first
    // +optional
    ScaleDown []string `json:"scaleDown,omitempty"`

    // DelayBetweenRoles is the delay between scaling different roles
    // +optional
    DelayBetweenRoles *metav1.Duration `json:"delayBetweenRoles,omitempty"`
}

type RatioEnforcementConfig struct {
    // Enabled turns on ratio enforcement
    // +optional
    Enabled bool `json:"enabled,omitempty"`

    // Ratios defines the target ratio between roles
    // Example: {"tokenizer:inference": "3:1"}
    // +optional
    Ratios map[string]string `json:"ratios,omitempty"`

    // Tolerance is the allowed deviation from the ratio (percentage)
    // +optional
    // +kubebuilder:validation:Minimum=0
    // +kubebuilder:validation:Maximum=100
    // +kubebuilder:default=20
    Tolerance int32 `json:"tolerance,omitempty"`
}

type BackpressureConfig struct {
    // Mode defines how to handle backpressure
    // +kubebuilder:validation:Enum={Block,Shed,Propagate}
    // +kubebuilder:default=Propagate
    Mode string `json:"mode,omitempty"`

    // QueueDepthThreshold triggers backpressure handling
    // +optional
    QueueDepthThreshold int32 `json:"queueDepthThreshold,omitempty"`

    // UpstreamScalingPause prevents upstream scaling when downstream is saturated
    // +optional
    UpstreamScalingPause bool `json:"upstreamScalingPause,omitempty"`
}

type HealthAggregationConfig struct {
    // Mode defines how role health is aggregated
    // +kubebuilder:validation:Enum={All,Any,Majority}
    // +kubebuilder:default=All
    Mode string `json:"mode,omitempty"`

    // CriticalRoles are roles that must be healthy for service to be healthy
    // +optional
    CriticalRoles []string `json:"criticalRoles,omitempty"`
}
```

### UpdateStrategyConfig

```go
// UpdateStrategyConfig defines service-level update behavior
type UpdateStrategyConfig struct {
    // Type of update strategy
    // +kubebuilder:validation:Enum={Sequential,Parallel,Interleaved}
    // +kubebuilder:default=Sequential
    Type string `json:"type,omitempty"`

    // Order defines the order of role updates for Sequential type
    // If not specified, uses reverse of routing pipeline
    // +optional
    Order []string `json:"order,omitempty"`

    // Paused stops any updates from being applied
    // +optional
    Paused bool `json:"paused,omitempty"`
}
```

### DisaggregatedServiceStatus

```go
// DisaggregatedServiceStatus defines the observed state
type DisaggregatedServiceStatus struct {
    // TotalReplicas across all roles
    TotalReplicas int32 `json:"totalReplicas,omitempty"`

    // ReadyReplicas across all roles
    ReadyReplicas int32 `json:"readyReplicas,omitempty"`

    // RoleCount is the number of roles
    RoleCount int32 `json:"roleCount,omitempty"`

    // Selector for HPA/BudAIScaler integration
    Selector string `json:"selector,omitempty"`

    // RoleStatuses contains per-role status
    RoleStatuses []RoleStatus `json:"roleStatuses,omitempty"`

    // Conditions represent the service state
    // +optional
    Conditions []metav1.Condition `json:"conditions,omitempty"`

    // ObservedGeneration is the generation observed by the controller
    ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

type RoleStatus struct {
    // Name of the role
    Name string `json:"name"`

    // Replicas is the current number of pods
    Replicas int32 `json:"replicas"`

    // ReadyReplicas is the number of ready pods
    ReadyReplicas int32 `json:"readyReplicas"`

    // AvailableReplicas is the number of available pods
    AvailableReplicas int32 `json:"availableReplicas"`

    // ServiceName is the name of the K8s Service for this role
    ServiceName string `json:"serviceName,omitempty"`

    // Conditions for this role
    // +optional
    Conditions []metav1.Condition `json:"conditions,omitempty"`
}
```

## Example Configurations

### Embedding Pipeline

```yaml
apiVersion: scaler.budecosystem.com/v1alpha1
kind: DisaggregatedService
metadata:
  name: bge-embedding-pipeline
  namespace: inference
spec:
  serviceType: Embedding

  roles:
    # Rust batching router
    - name: router
      roleType: Router
      replicas: 2
      minReplicas: 1
      maxReplicas: 5
      template:
        metadata:
          labels:
            role: router
        spec:
          containers:
            - name: router
              image: ghcr.io/budecosystem/infinity-router:latest
              ports:
                - containerPort: 8080
                  name: http
                - containerPort: 9090
                  name: metrics
              env:
                - name: TOKENIZER_ENDPOINT
                  value: "dns:///tokenizer-headless:50051"
                - name: INFERENCE_ENDPOINT
                  value: "dns:///inference-headless:50052"
                - name: TOKENIZER_BATCH_SIZE
                  value: "512"
                - name: INFERENCE_BATCH_SIZE
                  value: "512"
              resources:
                requests:
                  cpu: "500m"
                  memory: "256Mi"
                limits:
                  cpu: "2"
                  memory: "1Gi"
      service:
        type: LoadBalancer
        ports:
          - port: 8080
            targetPort: 8080
            name: http
      scalingConfig:
        metricsPort: 9090
        primaryMetric: "requests_per_second"
        targetUtilization: "1000"

    # CPU tokenizers
    - name: tokenizer
      roleType: Tokenizer
      replicas: 4
      minReplicas: 2
      maxReplicas: 20
      template:
        metadata:
          labels:
            role: tokenizer
        spec:
          containers:
            - name: tokenizer
              image: ghcr.io/budecosystem/infinity-tokenizer:latest
              ports:
                - containerPort: 50051
                  name: grpc
              resources:
                requests:
                  cpu: "2"
                  memory: "4Gi"
                limits:
                  cpu: "4"
                  memory: "8Gi"
      service:
        headless: true
        ports:
          - port: 50051
            targetPort: 50051
            name: grpc
      scalingConfig:
        primaryMetric: "cpu"
        targetUtilization: "70"
        coldStartDuration: "10s"
      dependsOn: []

    # GPU inference
    - name: inference
      roleType: Inference
      replicas: 2
      minReplicas: 1
      maxReplicas: 8
      template:
        metadata:
          labels:
            role: inference
        spec:
          containers:
            - name: inference
              image: ghcr.io/budecosystem/infinity-inference:latest
              ports:
                - containerPort: 50052
                  name: grpc
                - containerPort: 9091
                  name: metrics
              env:
                - name: MODEL_ID
                  value: "BAAI/bge-large-en-v1.5"
              resources:
                requests:
                  cpu: "2"
                  memory: "8Gi"
                  nvidia.com/gpu: "1"
                limits:
                  cpu: "4"
                  memory: "16Gi"
                  nvidia.com/gpu: "1"
      service:
        headless: true
        ports:
          - port: 50052
            targetPort: 50052
            name: grpc
      scalingConfig:
        metricsPort: 9091
        primaryMetric: "gpu_memory_utilization"
        targetUtilization: "80"
        coldStartDuration: "60s"
      dependsOn:
        - tokenizer

  routing:
    mode: Sequential
    entryPoint: router
    pipeline:
      - router
      - tokenizer
      - inference
    loadBalancing:
      strategy: RoundRobin
      dnsBased: true

  coordination:
    scalingOrder:
      scaleUp:
        - tokenizer    # Scale tokenizers first
        - inference    # Then inference
        - router       # Finally router
      scaleDown:
        - router       # Scale down router first
        - inference    # Then inference
        - tokenizer    # Finally tokenizers
      delayBetweenRoles: "30s"

    ratioEnforcement:
      enabled: true
      ratios:
        "tokenizer:inference": "3:1"
      tolerance: 25

    backpressureHandling:
      mode: Propagate
      queueDepthThreshold: 100
      upstreamScalingPause: true

  updateStrategy:
    type: Sequential
    order:
      - inference    # Update inference first (most critical)
      - tokenizer    # Then tokenizers
      - router       # Finally router
```

### LLM Prefill/Decode Pipeline

```yaml
apiVersion: scaler.budecosystem.com/v1alpha1
kind: DisaggregatedService
metadata:
  name: llama-70b-pd
  namespace: inference
spec:
  serviceType: LLM

  roles:
    # Prefill workers (smaller TP for compute-bound)
    - name: prefill
      roleType: Prefill
      replicas: 4
      minReplicas: 2
      maxReplicas: 16
      template:
        metadata:
          labels:
            role: prefill
        spec:
          containers:
            - name: vllm
              image: vllm/vllm-openai:latest
              args:
                - --model=meta-llama/Llama-3-70B-Instruct
                - --tensor-parallel-size=4
                - --disaggregated-prefill
                - --role=prefill
              ports:
                - containerPort: 8000
                  name: http
              resources:
                requests:
                  nvidia.com/gpu: "4"
                limits:
                  nvidia.com/gpu: "4"
      service:
        headless: true
        ports:
          - port: 8000
            targetPort: 8000
      scalingConfig:
        metricsPort: 8000
        metricsPath: "/metrics"
        primaryMetric: "vllm:num_requests_waiting"
        targetUtilization: "10"
        coldStartDuration: "180s"

    # Decode workers (larger TP for memory-bound)
    - name: decode
      roleType: Decode
      replicas: 2
      minReplicas: 1
      maxReplicas: 8
      template:
        metadata:
          labels:
            role: decode
        spec:
          containers:
            - name: vllm
              image: vllm/vllm-openai:latest
              args:
                - --model=meta-llama/Llama-3-70B-Instruct
                - --tensor-parallel-size=8
                - --disaggregated-prefill
                - --role=decode
              ports:
                - containerPort: 8000
                  name: http
              resources:
                requests:
                  nvidia.com/gpu: "8"
                limits:
                  nvidia.com/gpu: "8"
      service:
        headless: true
        ports:
          - port: 8000
            targetPort: 8000
      scalingConfig:
        metricsPort: 8000
        metricsPath: "/metrics"
        primaryMetric: "vllm:gpu_cache_usage_perc"
        targetUtilization: "85"
        coldStartDuration: "300s"
      dependsOn:
        - prefill

  routing:
    mode: Sequential
    pipeline:
      - prefill
      - decode
    loadBalancing:
      strategy: PrefixAware  # KV-cache aware routing

  coordination:
    scalingOrder:
      scaleUp:
        - decode     # Ensure decode capacity first
        - prefill    # Then add prefill
      scaleDown:
        - prefill    # Reduce prefill first
        - decode     # Then decode

    ratioEnforcement:
      enabled: true
      ratios:
        "prefill:decode": "2:1"
      tolerance: 30

    backpressureHandling:
      mode: Propagate
      upstreamScalingPause: true

  updateStrategy:
    type: Sequential
    order:
      - decode     # Update decode first (in-place if possible)
      - prefill
```

## Integration with BudAIScaler

The `DisaggregatedService` integrates with `BudAIScaler` through the existing `SubTargetSelector`:

```yaml
# Scale the tokenizer role
apiVersion: scaler.budecosystem.com/v1alpha1
kind: BudAIScaler
metadata:
  name: embedding-tokenizer-scaler
spec:
  scaleTargetRef:
    apiVersion: scaler.budecosystem.com/v1alpha1
    kind: DisaggregatedService
    name: bge-embedding-pipeline

  subTargetSelector:
    roleName: tokenizer

  minReplicas: 2
  maxReplicas: 20
  scalingStrategy: BudScaler

  metricsSources:
    - metricSourceType: resource
      targetMetric: cpu
      targetValue: "70"
    - metricSourceType: prometheus
      targetMetric: tokenizer_queue_depth
      targetValue: "50"
      promQL: "avg(tokenizer_queue_depth{service='bge-embedding-pipeline'})"

---
# Scale the inference role
apiVersion: scaler.budecosystem.com/v1alpha1
kind: BudAIScaler
metadata:
  name: embedding-inference-scaler
spec:
  scaleTargetRef:
    apiVersion: scaler.budecosystem.com/v1alpha1
    kind: DisaggregatedService
    name: bge-embedding-pipeline

  subTargetSelector:
    roleName: inference

  minReplicas: 1
  maxReplicas: 8
  scalingStrategy: BudScaler

  gpuConfig:
    enabled: true
    gpuMemoryThreshold: 80
    gpuComputeThreshold: 75

  metricsSources:
    - metricSourceType: prometheus
      targetMetric: inference_queue_depth
      targetValue: "30"
      promQL: "avg(inference_queue_depth{service='bge-embedding-pipeline'})"
```

## Controller Architecture

```
┌─────────────────────────────────────────────────────────────────────┐
│                DisaggregatedService Controller                      │
│                                                                     │
│  ┌─────────────────┐  ┌─────────────────┐  ┌─────────────────┐    │
│  │ RoleReconciler  │  │ ServiceCreator  │  │ StatusAggregator│    │
│  │                 │  │                 │  │                 │    │
│  │ - Create/Update │  │ - K8s Services  │  │ - Collect role  │    │
│  │   Deployments   │  │ - Headless SVCs │  │   statuses      │    │
│  │ - Per-role pods │  │ - DNS setup     │  │ - Aggregate     │    │
│  └─────────────────┘  └─────────────────┘  └─────────────────┘    │
│           │                   │                    │               │
│           └───────────────────┼────────────────────┘               │
│                               │                                    │
│  ┌─────────────────────────────────────────────────────────────┐  │
│  │                  CoordinationManager                         │  │
│  │                                                              │  │
│  │  - Enforce scaling order (via annotations/finalizers)       │  │
│  │  - Enforce ratio constraints                                 │  │
│  │  - Handle backpressure signals                              │  │
│  │  - Coordinate updates                                        │  │
│  └─────────────────────────────────────────────────────────────┘  │
│                               │                                    │
│  ┌─────────────────────────────────────────────────────────────┐  │
│  │                    Scale Subresource                         │  │
│  │                                                              │  │
│  │  GET  /scale         → returns role replicas                │  │
│  │  PUT  /scale         → updates role replicas                │  │
│  │  (per-role via query param: ?role=tokenizer)                │  │
│  └─────────────────────────────────────────────────────────────┘  │
└─────────────────────────────────────────────────────────────────────┘
```

### Key Controller Responsibilities

1. **Role Reconciliation**
   - Create Deployment for each role
   - Set owner references for garbage collection
   - Handle role dependencies (`dependsOn`)

2. **Service Management**
   - Create ClusterIP/Headless services per role
   - Configure DNS for gRPC load balancing

3. **Coordination Enforcement**
   - Scaling order via annotations that BudAIScaler respects
   - Ratio enforcement via admission webhook or reconcile loop
   - Backpressure signaling via status conditions

4. **Scale Subresource**
   - Implement `/scale` endpoint for HPA/BudAIScaler compatibility
   - Support per-role scaling via `subTargetSelector.roleName`

## Files to Create

```
api/scaler/v1alpha1/
├── disaggregatedservice_types.go      # CRD types
├── disaggregatedservice_webhook.go    # Validation webhook
└── zz_generated.deepcopy.go           # Auto-generated

pkg/controller/disaggregatedservice/
├── controller.go                       # Main reconciler
├── role_reconciler.go                  # Per-role reconciliation
├── service_creator.go                  # K8s Service creation
├── coordination_manager.go             # Cross-role coordination
├── status_aggregator.go                # Status collection
└── scale_handler.go                    # Scale subresource

config/crd/bases/
└── scaler.budecosystem.com_disaggregatedservices.yaml
```

---

## Implementation Plan

### Phase 1: Core CRD and Types

**Goal**: Define the DisaggregatedService CRD and basic types

| Task | File | Description |
|------|------|-------------|
| 1.1 | `api/scaler/v1alpha1/disaggregatedservice_types.go` | Create all type definitions (DisaggregatedService, RoleSpec, etc.) |
| 1.2 | `api/scaler/v1alpha1/groupversion_info.go` | Register new types with scheme |
| 1.3 | Run `make generate` | Generate deepcopy functions |
| 1.4 | Run `make manifests` | Generate CRD YAML |
| 1.5 | `config/crd/bases/scaler.budecosystem.com_disaggregatedservices.yaml` | Verify generated CRD |
| 1.6 | `config/samples/scaler_v1alpha1_disaggregatedservice_embedding.yaml` | Create sample for embedding |
| 1.7 | `config/samples/scaler_v1alpha1_disaggregatedservice_llm.yaml` | Create sample for LLM P/D |

**Deliverable**: CRD installable via `kubectl apply`

---

### Phase 2: Basic Controller - Role Management

**Goal**: Controller that creates Deployments and Services for each role

| Task | File | Description |
|------|------|-------------|
| 2.1 | `pkg/controller/disaggregatedservice/controller.go` | Main reconciler with Reconcile loop |
| 2.2 | `pkg/controller/disaggregatedservice/role_reconciler.go` | Create/update Deployment per role |
| 2.3 | `pkg/controller/disaggregatedservice/service_creator.go` | Create ClusterIP/Headless Service per role |
| 2.4 | `pkg/controller/disaggregatedservice/status_aggregator.go` | Aggregate status from all role Deployments |
| 2.5 | `cmd/main.go` | Register controller with manager |
| 2.6 | `config/rbac/role.yaml` | Add RBAC for Deployments, Services, Pods |

**Key behaviors**:
- Create Deployment `{service-name}-{role-name}` for each role
- Set owner references for garbage collection
- Create Service with appropriate type (ClusterIP/Headless)
- Handle role `dependsOn` for startup ordering
- Update status with per-role replica counts

**Deliverable**: `kubectl apply -f embedding-pipeline.yaml` creates all Deployments and Services

---

### Phase 3: Scale Subresource Integration

**Goal**: Enable BudAIScaler to scale individual roles

| Task | File | Description |
|------|------|-------------|
| 3.1 | `api/scaler/v1alpha1/disaggregatedservice_types.go` | Add scale subresource markers |
| 3.2 | `pkg/controller/disaggregatedservice/scale_handler.go` | Implement scale GET/PUT for roles |
| 3.3 | `pkg/controller/budaiscaler/scaler.go` | Add DisaggregatedService as scale target |
| 3.4 | `pkg/controller/budaiscaler/autoscaler.go` | Handle SubTargetSelector.roleName |
| 3.5 | Update tests | Test scaling individual roles |

**Key behaviors**:
- `GET /scale?role=tokenizer` returns tokenizer replica count
- `PUT /scale?role=tokenizer` updates tokenizer replicas
- BudAIScaler with `subTargetSelector.roleName: tokenizer` scales only that role
- Respect `minReplicas`/`maxReplicas` from RoleSpec

**Deliverable**: BudAIScaler can scale individual roles of DisaggregatedService

---

### Phase 4: Coordination Features

**Goal**: Implement cross-role coordination (scaling order, ratios)

| Task | File | Description |
|------|------|-------------|
| 4.1 | `pkg/controller/disaggregatedservice/coordination_manager.go` | Core coordination logic |
| 4.2 | Scaling order enforcement | Add annotations for BudAIScaler to respect order |
| 4.3 | Ratio enforcement | Adjust replicas to maintain configured ratios |
| 4.4 | `api/scaler/v1alpha1/disaggregatedservice_webhook.go` | Validate coordination config |
| 4.5 | Status conditions | Add conditions for coordination state |

**Key behaviors**:
- When scaling up, follow `coordination.scalingOrder.scaleUp` order
- When scaling down, follow `coordination.scalingOrder.scaleDown` order
- If ratio enforcement enabled, adjust replicas to stay within tolerance
- Add `ScalingBlocked` condition when coordination prevents scaling

**Deliverable**: Coordinated scaling across roles

---

### Phase 5: Update Strategy

**Goal**: Implement rolling updates with role ordering

| Task | File | Description |
|------|------|-------------|
| 5.1 | `pkg/controller/disaggregatedservice/update_controller.go` | Handle spec changes |
| 5.2 | Sequential updates | Update roles in configured order |
| 5.3 | Per-role strategy | Support RollingUpdate/Recreate per role |
| 5.4 | Pause support | Implement `updateStrategy.paused` |

**Key behaviors**:
- When spec changes, update roles in `updateStrategy.order`
- Wait for role to be fully ready before updating next
- Support in-place updates for GPU roles (future)

**Deliverable**: Safe, ordered rollouts

---

### Phase 6: Backpressure Handling

**Goal**: React to downstream saturation

| Task | File | Description |
|------|------|-------------|
| 6.1 | `pkg/controller/disaggregatedservice/backpressure.go` | Monitor queue depths |
| 6.2 | Integration with metrics | Fetch queue metrics from router |
| 6.3 | Scaling pause | Block upstream scaling when downstream saturated |
| 6.4 | Status conditions | Add `BackpressureDetected` condition |

**Key behaviors**:
- Monitor `queueDepthThreshold` from router metrics
- When exceeded, set annotation to pause upstream BudAIScaler
- Clear when queue depth drops below threshold

**Deliverable**: Backpressure-aware scaling

---

### Phase 7: Helm Chart and Documentation

**Goal**: Production-ready deployment

| Task | File | Description |
|------|------|-------------|
| 7.1 | `charts/scaler/templates/disaggregatedservice-crd.yaml` | Add CRD to Helm chart |
| 7.2 | `charts/scaler/templates/disaggregatedservice-rbac.yaml` | RBAC for controller |
| 7.3 | `docs/disaggregated-service.md` | User documentation |
| 7.4 | `docs/examples/embedding-pipeline.md` | Embedding tutorial |
| 7.5 | `docs/examples/llm-pd-pipeline.md` | LLM P/D tutorial |

**Deliverable**: Helm-installable with documentation

---

## Task Summary

| Phase | Tasks | Priority | Dependencies |
|-------|-------|----------|--------------|
| Phase 1: Core CRD | 7 | P0 | None |
| Phase 2: Basic Controller | 6 | P0 | Phase 1 |
| Phase 3: Scale Subresource | 5 | P0 | Phase 2 |
| Phase 4: Coordination | 5 | P1 | Phase 3 |
| Phase 5: Update Strategy | 4 | P1 | Phase 2 |
| Phase 6: Backpressure | 4 | P2 | Phase 4 |
| Phase 7: Helm & Docs | 5 | P1 | Phase 3 |

**Total: 36 tasks**

---

## MVP Scope (Phases 1-3)

For initial release, implement Phases 1-3:

1. **CRD with types** - Define all structures
2. **Basic controller** - Create Deployments/Services per role
3. **Scale subresource** - Enable BudAIScaler integration

This gives you a working disaggregated embedding pipeline that can be deployed and scaled.

Coordination features (Phase 4+) can be added incrementally.
