/*
Copyright 2024 Bud Studio.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ds
// +kubebuilder:printcolumn:name="TYPE",type="string",JSONPath=".spec.serviceType"
// +kubebuilder:printcolumn:name="ROLES",type="integer",JSONPath=".status.roleCount"
// +kubebuilder:printcolumn:name="READY",type="integer",JSONPath=".status.readyReplicas"
// +kubebuilder:printcolumn:name="TOTAL",type="integer",JSONPath=".status.totalReplicas"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"

// DisaggregatedService manages multi-role inference workloads where different
// phases of the inference pipeline run on separate pods with heterogeneous
// resource requirements.
//
// Use Cases:
// - Embedding: Router (CPU) + Tokenizer (CPU) + Inference (GPU)
// - LLM P/D: Prefill (GPU) + Decode (GPU) with different TP configurations
// - RAG Pipeline: Encode + Retrieve + Generate
type DisaggregatedService struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   DisaggregatedServiceSpec   `json:"spec,omitempty"`
	Status DisaggregatedServiceStatus `json:"status,omitempty"`
}

// DisaggregatedServiceSpec defines the desired state of DisaggregatedService.
type DisaggregatedServiceSpec struct {
	// ServiceType categorizes the disaggregation pattern.
	// +kubebuilder:validation:Enum={Embedding,LLM,Custom}
	ServiceType ServiceType `json:"serviceType"`

	// Roles defines the components of the disaggregated service.
	// Each role represents a distinct phase in the inference pipeline.
	// +kubebuilder:validation:MinItems=1
	Roles []RoleSpec `json:"roles"`

	// Routing configures how requests flow between roles.
	// +optional
	Routing *RoutingConfig `json:"routing,omitempty"`

	// Coordination configures cross-role behavior including scaling order
	// and ratio enforcement.
	// +optional
	Coordination *CoordinationConfig `json:"coordination,omitempty"`

	// UpdateStrategy configures how updates are rolled out across roles.
	// +optional
	UpdateStrategy *DSUpdateStrategyConfig `json:"updateStrategy,omitempty"`

	// ServiceAccountName for all pods in this service.
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
}

// ServiceType defines the type of disaggregated service.
type ServiceType string

const (
	// ServiceTypeEmbedding is for embedding inference pipelines.
	// Typical roles: router, tokenizer, inference
	ServiceTypeEmbedding ServiceType = "Embedding"

	// ServiceTypeLLM is for LLM prefill/decode disaggregation.
	// Typical roles: prefill, decode
	ServiceTypeLLM ServiceType = "LLM"

	// ServiceTypeCustom is for custom pipeline configurations.
	ServiceTypeCustom ServiceType = "Custom"
)

// RoleSpec defines a single role in the disaggregated service.
type RoleSpec struct {
	// Name uniquely identifies this role within the service.
	// For Embedding: "router", "tokenizer", "inference"
	// For LLM: "prefill", "decode"
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// RoleType categorizes this role's function in the pipeline.
	// +kubebuilder:validation:Enum={Router,Tokenizer,Inference,Prefill,Decode,Custom}
	RoleType RoleType `json:"roleType"`

	// Replicas is the desired number of pods for this role.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=1
	Replicas *int32 `json:"replicas,omitempty"`

	// MinReplicas is the minimum number of replicas for autoscaling.
	// Used by BudAIScaler when targeting this role.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MinReplicas *int32 `json:"minReplicas,omitempty"`

	// MaxReplicas is the maximum number of replicas for autoscaling.
	// Used by BudAIScaler when targeting this role.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxReplicas *int32 `json:"maxReplicas,omitempty"`

	// Template is the pod template for this role.
	// This follows the same structure as a Deployment's pod template.
	// +kubebuilder:validation:Required
	// +kubebuilder:pruning:PreserveUnknownFields
	Template corev1.PodTemplateSpec `json:"template"`

	// Service configures the Kubernetes Service for this role.
	// +optional
	Service *RoleServiceConfig `json:"service,omitempty"`

	// ScalingConfig provides hints for autoscaling this role.
	// +optional
	ScalingConfig *RoleScalingConfig `json:"scalingConfig,omitempty"`

	// DependsOn lists roles that must be ready before this role starts.
	// Used for startup ordering.
	// +optional
	DependsOn []string `json:"dependsOn,omitempty"`

	// UpdateStrategy for this specific role (overrides service-level).
	// +optional
	UpdateStrategy *RoleUpdateStrategy `json:"updateStrategy,omitempty"`
}

// RoleType defines the function of a role in the pipeline.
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

// RoleServiceConfig configures the Kubernetes Service for a role.
type RoleServiceConfig struct {
	// Type of service to create.
	// +optional
	// +kubebuilder:validation:Enum={ClusterIP,LoadBalancer,NodePort}
	// +kubebuilder:default=ClusterIP
	Type corev1.ServiceType `json:"type,omitempty"`

	// Ports exposed by this service.
	// If not specified, ports are inferred from the container spec.
	// +optional
	Ports []corev1.ServicePort `json:"ports,omitempty"`

	// Headless creates a headless service for DNS-based discovery.
	// Used for gRPC client-side load balancing.
	// +optional
	// +kubebuilder:default=false
	Headless bool `json:"headless,omitempty"`

	// Annotations to add to the service.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// RoleScalingConfig provides hints for autoscaling this role.
type RoleScalingConfig struct {
	// MetricsPort where this role exposes Prometheus metrics.
	// +optional
	MetricsPort int32 `json:"metricsPort,omitempty"`

	// MetricsPath for Prometheus scraping.
	// +optional
	// +kubebuilder:default="/metrics"
	MetricsPath string `json:"metricsPath,omitempty"`

	// PrimaryMetric is the main metric to use for scaling decisions.
	// +optional
	PrimaryMetric string `json:"primaryMetric,omitempty"`

	// TargetUtilization is the target value for the primary metric.
	// +optional
	TargetUtilization string `json:"targetUtilization,omitempty"`

	// ScaleToZero allows this role to scale to zero replicas.
	// +optional
	// +kubebuilder:default=false
	ScaleToZero bool `json:"scaleToZero,omitempty"`

	// ColdStartDuration is the expected time for a pod to become ready.
	// Used for proactive scaling decisions.
	// +optional
	ColdStartDuration *metav1.Duration `json:"coldStartDuration,omitempty"`
}

// RoleUpdateStrategy configures how a role is updated.
type RoleUpdateStrategy struct {
	// Type of update strategy.
	// +optional
	// +kubebuilder:validation:Enum={RollingUpdate,Recreate}
	// +kubebuilder:default=RollingUpdate
	Type string `json:"type,omitempty"`

	// RollingUpdate configuration.
	// +optional
	RollingUpdate *RollingUpdateConfig `json:"rollingUpdate,omitempty"`
}

// RollingUpdateConfig defines rolling update parameters.
type RollingUpdateConfig struct {
	// MaxUnavailable is the maximum number of pods that can be unavailable during update.
	// +optional
	MaxUnavailable *intstr.IntOrString `json:"maxUnavailable,omitempty"`

	// MaxSurge is the maximum number of pods that can be created over the desired number.
	// +optional
	MaxSurge *intstr.IntOrString `json:"maxSurge,omitempty"`
}

// RoutingConfig defines how requests flow between roles.
type RoutingConfig struct {
	// Mode defines the routing pattern.
	// +optional
	// +kubebuilder:validation:Enum={Sequential,Parallel,Custom}
	// +kubebuilder:default=Sequential
	Mode RoutingMode `json:"mode,omitempty"`

	// EntryPoint is the role that receives external requests.
	// +optional
	EntryPoint string `json:"entryPoint,omitempty"`

	// Pipeline defines the order of role execution for Sequential mode.
	// +optional
	Pipeline []string `json:"pipeline,omitempty"`

	// LoadBalancing configures inter-role load balancing.
	// +optional
	LoadBalancing *LoadBalancingConfig `json:"loadBalancing,omitempty"`
}

// RoutingMode defines the routing pattern.
type RoutingMode string

const (
	RoutingModeSequential RoutingMode = "Sequential"
	RoutingModeParallel   RoutingMode = "Parallel"
	RoutingModeCustom     RoutingMode = "Custom"
)

// LoadBalancingConfig configures inter-role load balancing.
type LoadBalancingConfig struct {
	// Strategy for load balancing between role instances.
	// +optional
	// +kubebuilder:validation:Enum={RoundRobin,LeastConnections,Random,PrefixAware}
	// +kubebuilder:default=RoundRobin
	Strategy string `json:"strategy,omitempty"`

	// DNSBased uses DNS for service discovery (for gRPC client-side LB).
	// +optional
	// +kubebuilder:default=false
	DNSBased bool `json:"dnsBased,omitempty"`
}

// CoordinationConfig defines cross-role coordination behavior.
type CoordinationConfig struct {
	// ScalingOrder defines the order in which roles should scale.
	// +optional
	ScalingOrder *ScalingOrderConfig `json:"scalingOrder,omitempty"`

	// RatioEnforcement ensures roles maintain specific replica ratios.
	// +optional
	RatioEnforcement *RatioEnforcementConfig `json:"ratioEnforcement,omitempty"`

	// BackpressureHandling configures how to handle downstream saturation.
	// +optional
	BackpressureHandling *BackpressureConfig `json:"backpressureHandling,omitempty"`

	// HealthAggregation configures how role health affects service health.
	// +optional
	HealthAggregation *HealthAggregationConfig `json:"healthAggregation,omitempty"`
}

// ScalingOrderConfig defines the order for scaling operations.
type ScalingOrderConfig struct {
	// ScaleUp defines the order for scaling up.
	// Roles earlier in the list scale first.
	// +optional
	ScaleUp []string `json:"scaleUp,omitempty"`

	// ScaleDown defines the order for scaling down.
	// Roles earlier in the list scale first.
	// +optional
	ScaleDown []string `json:"scaleDown,omitempty"`

	// DelayBetweenRoles is the delay between scaling different roles.
	// +optional
	DelayBetweenRoles *metav1.Duration `json:"delayBetweenRoles,omitempty"`
}

// RatioEnforcementConfig ensures roles maintain specific replica ratios.
type RatioEnforcementConfig struct {
	// Enabled turns on ratio enforcement.
	// +optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled,omitempty"`

	// Ratios defines the target ratio between roles.
	// Format: {"role1:role2": "3:1"} means 3 role1 pods per 1 role2 pod.
	// +optional
	Ratios map[string]string `json:"ratios,omitempty"`

	// Tolerance is the allowed deviation from the ratio (percentage).
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=20
	Tolerance int32 `json:"tolerance,omitempty"`
}

// BackpressureConfig configures backpressure handling.
type BackpressureConfig struct {
	// Mode defines how to handle backpressure.
	// +optional
	// +kubebuilder:validation:Enum={Block,Shed,Propagate}
	// +kubebuilder:default=Propagate
	Mode string `json:"mode,omitempty"`

	// QueueDepthThreshold triggers backpressure handling when exceeded.
	// +optional
	QueueDepthThreshold int32 `json:"queueDepthThreshold,omitempty"`

	// UpstreamScalingPause prevents upstream scaling when downstream is saturated.
	// +optional
	// +kubebuilder:default=false
	UpstreamScalingPause bool `json:"upstreamScalingPause,omitempty"`
}

// HealthAggregationConfig configures how role health is aggregated.
type HealthAggregationConfig struct {
	// Mode defines how role health is aggregated.
	// +optional
	// +kubebuilder:validation:Enum={All,Any,Majority}
	// +kubebuilder:default=All
	Mode string `json:"mode,omitempty"`

	// CriticalRoles are roles that must be healthy for service to be healthy.
	// +optional
	CriticalRoles []string `json:"criticalRoles,omitempty"`
}

// DSUpdateStrategyConfig defines service-level update behavior.
// Named DSUpdateStrategyConfig to avoid conflict with other UpdateStrategyConfig types.
type DSUpdateStrategyConfig struct {
	// Type of update strategy.
	// +optional
	// +kubebuilder:validation:Enum={Sequential,Parallel,Interleaved}
	// +kubebuilder:default=Sequential
	Type string `json:"type,omitempty"`

	// Order defines the order of role updates for Sequential type.
	// If not specified, uses reverse of routing pipeline.
	// +optional
	Order []string `json:"order,omitempty"`

	// Paused stops any updates from being applied.
	// +optional
	// +kubebuilder:default=false
	Paused bool `json:"paused,omitempty"`
}

// DisaggregatedServiceStatus defines the observed state of DisaggregatedService.
type DisaggregatedServiceStatus struct {
	// TotalReplicas is the total number of replicas across all roles.
	TotalReplicas int32 `json:"totalReplicas,omitempty"`

	// ReadyReplicas is the total number of ready replicas across all roles.
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`

	// AvailableReplicas is the total number of available replicas.
	AvailableReplicas int32 `json:"availableReplicas,omitempty"`

	// RoleCount is the number of roles in the service.
	RoleCount int32 `json:"roleCount,omitempty"`

	// Selector is the label selector for pods managed by this service.
	// Used for HPA/BudAIScaler integration.
	Selector string `json:"selector,omitempty"`

	// RoleStatuses contains per-role status information.
	// +optional
	RoleStatuses []RoleStatus `json:"roleStatuses,omitempty"`

	// Conditions represent the current state of the service.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation observed by the controller.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// RoleStatus contains status information for a single role.
type RoleStatus struct {
	// Name of the role.
	Name string `json:"name"`

	// Replicas is the current number of pods.
	Replicas int32 `json:"replicas"`

	// ReadyReplicas is the number of ready pods.
	ReadyReplicas int32 `json:"readyReplicas"`

	// AvailableReplicas is the number of available pods.
	AvailableReplicas int32 `json:"availableReplicas"`

	// UpdatedReplicas is the number of pods with the current spec.
	UpdatedReplicas int32 `json:"updatedReplicas,omitempty"`

	// DeploymentName is the name of the Deployment for this role.
	DeploymentName string `json:"deploymentName,omitempty"`

	// ServiceName is the name of the K8s Service for this role.
	ServiceName string `json:"serviceName,omitempty"`

	// Conditions for this role.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Condition types for DisaggregatedService.
const (
	// DSConditionReady indicates the service is ready.
	DSConditionReady = "Ready"

	// DSConditionRolesReady indicates all roles are ready.
	DSConditionRolesReady = "RolesReady"

	// DSConditionProgressing indicates the service is progressing.
	DSConditionProgressing = "Progressing"

	// DSConditionDegraded indicates the service is degraded.
	DSConditionDegraded = "Degraded"
)

// +kubebuilder:object:root=true

// DisaggregatedServiceList contains a list of DisaggregatedService.
type DisaggregatedServiceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []DisaggregatedService `json:"items"`
}

func init() {
	SchemeBuilder.Register(&DisaggregatedService{}, &DisaggregatedServiceList{})
}

// GetReplicas returns the replica count for a role, defaulting to 1.
func (r *RoleSpec) GetReplicas() int32 {
	if r.Replicas == nil {
		return 1
	}
	return *r.Replicas
}

// GetMinReplicas returns the minimum replicas for a role.
func (r *RoleSpec) GetMinReplicas() int32 {
	if r.MinReplicas == nil {
		return 0
	}
	return *r.MinReplicas
}

// GetMaxReplicas returns the maximum replicas for a role.
func (r *RoleSpec) GetMaxReplicas() int32 {
	if r.MaxReplicas == nil {
		return 100 // Default max
	}
	return *r.MaxReplicas
}

// GetRole returns the RoleSpec for a given role name, or nil if not found.
func (s *DisaggregatedServiceSpec) GetRole(name string) *RoleSpec {
	for i := range s.Roles {
		if s.Roles[i].Name == name {
			return &s.Roles[i]
		}
	}
	return nil
}

// GetRoleStatus returns the RoleStatus for a given role name, or nil if not found.
func (s *DisaggregatedServiceStatus) GetRoleStatus(name string) *RoleStatus {
	for i := range s.RoleStatuses {
		if s.RoleStatuses[i].Name == name {
			return &s.RoleStatuses[i]
		}
	}
	return nil
}
