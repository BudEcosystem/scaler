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

package disaggregatedservice

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	scalerv1alpha1 "github.com/BudEcosystem/scaler/api/scaler/v1alpha1"
)

const (
	// DefaultRequeueInterval is the default interval between reconciliations.
	DefaultRequeueInterval = 30 * time.Second

	// FinalizerName is the finalizer name for DisaggregatedService resources.
	FinalizerName = "scaler.bud.studio/disaggregated-service-finalizer"

	// LabelManagedBy is the label key for identifying the manager.
	LabelManagedBy = "app.kubernetes.io/managed-by"

	// LabelManagedByValue is the value for the managed-by label.
	LabelManagedByValue = "disaggregated-service-controller"

	// LabelServiceName is the label key for the service name.
	LabelServiceName = "scaler.bud.studio/service-name"

	// LabelRoleName is the label key for the role name.
	LabelRoleName = "scaler.bud.studio/role-name"

	// LabelRoleType is the label key for the role type.
	LabelRoleType = "scaler.bud.studio/role-type"
)

// DisaggregatedServiceReconciler reconciles a DisaggregatedService object.
type DisaggregatedServiceReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// NewDisaggregatedServiceReconciler creates a new DisaggregatedServiceReconciler.
func NewDisaggregatedServiceReconciler(c client.Client, scheme *runtime.Scheme) *DisaggregatedServiceReconciler {
	return &DisaggregatedServiceReconciler{
		Client: c,
		Scheme: scheme,
	}
}

// +kubebuilder:rbac:groups=scaler.bud.studio,resources=disaggregatedservices,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=scaler.bud.studio,resources=disaggregatedservices/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=scaler.bud.studio,resources=disaggregatedservices/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile handles DisaggregatedService reconciliation.
func (r *DisaggregatedServiceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling DisaggregatedService", "name", req.Name, "namespace", req.Namespace)

	// Fetch the DisaggregatedService instance
	ds := &scalerv1alpha1.DisaggregatedService{}
	if err := r.Get(ctx, req.NamespacedName, ds); err != nil {
		if errors.IsNotFound(err) {
			logger.Info("DisaggregatedService not found, may have been deleted")
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Failed to get DisaggregatedService")
		return ctrl.Result{}, err
	}

	// Handle finalizer
	if ds.DeletionTimestamp != nil {
		if controllerutil.ContainsFinalizer(ds, FinalizerName) {
			// Clean up resources
			if err := r.cleanupResources(ctx, ds); err != nil {
				logger.Error(err, "Failed to cleanup resources")
				return ctrl.Result{}, err
			}

			// Remove finalizer
			controllerutil.RemoveFinalizer(ds, FinalizerName)
			if err := r.Update(ctx, ds); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add finalizer if not present
	if !controllerutil.ContainsFinalizer(ds, FinalizerName) {
		controllerutil.AddFinalizer(ds, FinalizerName)
		if err := r.Update(ctx, ds); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Reconcile each role
	var roleStatuses []scalerv1alpha1.RoleStatus
	for _, role := range ds.Spec.Roles {
		roleStatus, err := r.reconcileRole(ctx, ds, &role)
		if err != nil {
			logger.Error(err, "Failed to reconcile role", "role", role.Name)
			// Continue with other roles, but record the error
			roleStatus = scalerv1alpha1.RoleStatus{
				Name: role.Name,
				Conditions: []metav1.Condition{
					{
						Type:               "Ready",
						Status:             metav1.ConditionFalse,
						Reason:             "ReconciliationFailed",
						Message:            err.Error(),
						LastTransitionTime: metav1.Now(),
					},
				},
			}
		}
		roleStatuses = append(roleStatuses, roleStatus)
	}

	// Update status
	if err := r.updateStatus(ctx, ds, roleStatuses); err != nil {
		logger.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	logger.Info("Successfully reconciled DisaggregatedService")
	return ctrl.Result{RequeueAfter: DefaultRequeueInterval}, nil
}

// reconcileRole reconciles a single role (creates/updates Deployment and Service).
func (r *DisaggregatedServiceReconciler) reconcileRole(ctx context.Context, ds *scalerv1alpha1.DisaggregatedService, role *scalerv1alpha1.RoleSpec) (scalerv1alpha1.RoleStatus, error) {
	logger := log.FromContext(ctx)
	logger.V(1).Info("Reconciling role", "role", role.Name)

	// Check dependencies
	if len(role.DependsOn) > 0 {
		for _, dep := range role.DependsOn {
			depReady, err := r.isRoleReady(ctx, ds, dep)
			if err != nil {
				return scalerv1alpha1.RoleStatus{Name: role.Name}, fmt.Errorf("failed to check dependency %s: %w", dep, err)
			}
			if !depReady {
				logger.Info("Waiting for dependency to be ready", "role", role.Name, "dependency", dep)
				return scalerv1alpha1.RoleStatus{
					Name: role.Name,
					Conditions: []metav1.Condition{
						{
							Type:               "Ready",
							Status:             metav1.ConditionFalse,
							Reason:             "WaitingForDependency",
							Message:            fmt.Sprintf("Waiting for dependency %s to be ready", dep),
							LastTransitionTime: metav1.Now(),
						},
					},
				}, nil
			}
		}
	}

	// Reconcile Deployment
	deployment, err := r.reconcileDeployment(ctx, ds, role)
	if err != nil {
		return scalerv1alpha1.RoleStatus{Name: role.Name}, fmt.Errorf("failed to reconcile deployment: %w", err)
	}

	// Reconcile Service
	serviceName, err := r.reconcileService(ctx, ds, role)
	if err != nil {
		return scalerv1alpha1.RoleStatus{Name: role.Name}, fmt.Errorf("failed to reconcile service: %w", err)
	}

	// Build role status
	status := scalerv1alpha1.RoleStatus{
		Name:              role.Name,
		Replicas:          deployment.Status.Replicas,
		ReadyReplicas:     deployment.Status.ReadyReplicas,
		AvailableReplicas: deployment.Status.AvailableReplicas,
		UpdatedReplicas:   deployment.Status.UpdatedReplicas,
		DeploymentName:    deployment.Name,
		ServiceName:       serviceName,
	}

	// Set conditions based on deployment status
	if deployment.Status.ReadyReplicas == deployment.Status.Replicas && deployment.Status.Replicas > 0 {
		status.Conditions = []metav1.Condition{
			{
				Type:               "Ready",
				Status:             metav1.ConditionTrue,
				Reason:             "AllReplicasReady",
				Message:            "All replicas are ready",
				LastTransitionTime: metav1.Now(),
			},
		}
	} else {
		status.Conditions = []metav1.Condition{
			{
				Type:               "Ready",
				Status:             metav1.ConditionFalse,
				Reason:             "ReplicasNotReady",
				Message:            fmt.Sprintf("%d/%d replicas ready", deployment.Status.ReadyReplicas, deployment.Status.Replicas),
				LastTransitionTime: metav1.Now(),
			},
		}
	}

	return status, nil
}

// reconcileDeployment creates or updates the Deployment for a role.
func (r *DisaggregatedServiceReconciler) reconcileDeployment(ctx context.Context, ds *scalerv1alpha1.DisaggregatedService, role *scalerv1alpha1.RoleSpec) (*appsv1.Deployment, error) {
	logger := log.FromContext(ctx)
	deploymentName := fmt.Sprintf("%s-%s", ds.Name, role.Name)

	// Build desired deployment
	deployment := r.buildDeployment(ds, role)

	// Check if deployment exists
	existingDeployment := &appsv1.Deployment{}
	err := r.Get(ctx, types.NamespacedName{Name: deploymentName, Namespace: ds.Namespace}, existingDeployment)

	if err != nil {
		if errors.IsNotFound(err) {
			// Create new deployment
			logger.Info("Creating Deployment", "name", deploymentName)
			if err := r.Create(ctx, deployment); err != nil {
				return nil, fmt.Errorf("failed to create deployment: %w", err)
			}
			return deployment, nil
		}
		return nil, fmt.Errorf("failed to get deployment: %w", err)
	}

	// Update existing deployment
	existingDeployment.Spec = deployment.Spec
	existingDeployment.Labels = deployment.Labels
	logger.V(1).Info("Updating Deployment", "name", deploymentName)
	if err := r.Update(ctx, existingDeployment); err != nil {
		return nil, fmt.Errorf("failed to update deployment: %w", err)
	}

	return existingDeployment, nil
}

// buildDeployment builds a Deployment for a role.
func (r *DisaggregatedServiceReconciler) buildDeployment(ds *scalerv1alpha1.DisaggregatedService, role *scalerv1alpha1.RoleSpec) *appsv1.Deployment {
	deploymentName := fmt.Sprintf("%s-%s", ds.Name, role.Name)
	replicas := role.GetReplicas()

	// Build labels
	labels := map[string]string{
		LabelManagedBy:   LabelManagedByValue,
		LabelServiceName: ds.Name,
		LabelRoleName:    role.Name,
		LabelRoleType:    string(role.RoleType),
	}

	// Merge with template labels
	podLabels := make(map[string]string)
	for k, v := range labels {
		podLabels[k] = v
	}
	for k, v := range role.Template.Labels {
		podLabels[k] = v
	}

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      deploymentName,
			Namespace: ds.Namespace,
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(ds, scalerv1alpha1.GroupVersion.WithKind("DisaggregatedService")),
			},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					LabelServiceName: ds.Name,
					LabelRoleName:    role.Name,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      podLabels,
					Annotations: role.Template.Annotations,
				},
				Spec: role.Template.Spec,
			},
		},
	}

	// Apply update strategy
	if role.UpdateStrategy != nil {
		if role.UpdateStrategy.Type == "Recreate" {
			deployment.Spec.Strategy.Type = appsv1.RecreateDeploymentStrategyType
		} else {
			deployment.Spec.Strategy.Type = appsv1.RollingUpdateDeploymentStrategyType
			if role.UpdateStrategy.RollingUpdate != nil {
				deployment.Spec.Strategy.RollingUpdate = &appsv1.RollingUpdateDeployment{
					MaxUnavailable: role.UpdateStrategy.RollingUpdate.MaxUnavailable,
					MaxSurge:       role.UpdateStrategy.RollingUpdate.MaxSurge,
				}
			}
		}
	}

	// Set service account if specified
	if ds.Spec.ServiceAccountName != "" && deployment.Spec.Template.Spec.ServiceAccountName == "" {
		deployment.Spec.Template.Spec.ServiceAccountName = ds.Spec.ServiceAccountName
	}

	return deployment
}

// reconcileService creates or updates the Service for a role.
func (r *DisaggregatedServiceReconciler) reconcileService(ctx context.Context, ds *scalerv1alpha1.DisaggregatedService, role *scalerv1alpha1.RoleSpec) (string, error) {
	logger := log.FromContext(ctx)

	// Skip if no service config
	if role.Service == nil {
		return "", nil
	}

	serviceName := fmt.Sprintf("%s-%s", ds.Name, role.Name)
	if role.Service.Headless {
		serviceName = fmt.Sprintf("%s-%s-headless", ds.Name, role.Name)
	}

	// Build desired service
	service := r.buildService(ds, role, serviceName)

	// Check if service exists
	existingService := &corev1.Service{}
	err := r.Get(ctx, types.NamespacedName{Name: serviceName, Namespace: ds.Namespace}, existingService)

	if err != nil {
		if errors.IsNotFound(err) {
			// Create new service
			logger.Info("Creating Service", "name", serviceName)
			if err := r.Create(ctx, service); err != nil {
				return "", fmt.Errorf("failed to create service: %w", err)
			}
			return serviceName, nil
		}
		return "", fmt.Errorf("failed to get service: %w", err)
	}

	// Update existing service (preserve ClusterIP)
	existingService.Spec.Ports = service.Spec.Ports
	existingService.Spec.Selector = service.Spec.Selector
	existingService.Labels = service.Labels
	if service.Spec.ClusterIP == corev1.ClusterIPNone {
		existingService.Spec.ClusterIP = corev1.ClusterIPNone
	}
	logger.V(1).Info("Updating Service", "name", serviceName)
	if err := r.Update(ctx, existingService); err != nil {
		return "", fmt.Errorf("failed to update service: %w", err)
	}

	return serviceName, nil
}

// buildService builds a Service for a role.
func (r *DisaggregatedServiceReconciler) buildService(ds *scalerv1alpha1.DisaggregatedService, role *scalerv1alpha1.RoleSpec, serviceName string) *corev1.Service {
	labels := map[string]string{
		LabelManagedBy:   LabelManagedByValue,
		LabelServiceName: ds.Name,
		LabelRoleName:    role.Name,
		LabelRoleType:    string(role.RoleType),
	}

	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:        serviceName,
			Namespace:   ds.Namespace,
			Labels:      labels,
			Annotations: role.Service.Annotations,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(ds, scalerv1alpha1.GroupVersion.WithKind("DisaggregatedService")),
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{
				LabelServiceName: ds.Name,
				LabelRoleName:    role.Name,
			},
			Ports: role.Service.Ports,
			Type:  role.Service.Type,
		},
	}

	// Set headless if requested
	if role.Service.Headless {
		service.Spec.ClusterIP = corev1.ClusterIPNone
	}

	// Default to ClusterIP if not specified
	if service.Spec.Type == "" {
		service.Spec.Type = corev1.ServiceTypeClusterIP
	}

	// Infer ports from container if not specified
	if len(service.Spec.Ports) == 0 && len(role.Template.Spec.Containers) > 0 {
		for _, container := range role.Template.Spec.Containers {
			for _, port := range container.Ports {
				service.Spec.Ports = append(service.Spec.Ports, corev1.ServicePort{
					Name:       port.Name,
					Port:       port.ContainerPort,
					TargetPort: intstr.FromInt(int(port.ContainerPort)),
					Protocol:   port.Protocol,
				})
			}
		}
	}

	return service
}

// isRoleReady checks if a role is ready (all replicas are ready).
func (r *DisaggregatedServiceReconciler) isRoleReady(ctx context.Context, ds *scalerv1alpha1.DisaggregatedService, roleName string) (bool, error) {
	deploymentName := fmt.Sprintf("%s-%s", ds.Name, roleName)
	deployment := &appsv1.Deployment{}
	if err := r.Get(ctx, types.NamespacedName{Name: deploymentName, Namespace: ds.Namespace}, deployment); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}

	return deployment.Status.ReadyReplicas > 0 && deployment.Status.ReadyReplicas == deployment.Status.Replicas, nil
}

// updateStatus updates the DisaggregatedService status.
func (r *DisaggregatedServiceReconciler) updateStatus(ctx context.Context, ds *scalerv1alpha1.DisaggregatedService, roleStatuses []scalerv1alpha1.RoleStatus) error {
	// Calculate totals
	var totalReplicas, readyReplicas, availableReplicas int32
	allReady := true

	for _, rs := range roleStatuses {
		totalReplicas += rs.Replicas
		readyReplicas += rs.ReadyReplicas
		availableReplicas += rs.AvailableReplicas

		// Check if role is ready
		roleReady := false
		for _, cond := range rs.Conditions {
			if cond.Type == "Ready" && cond.Status == metav1.ConditionTrue {
				roleReady = true
				break
			}
		}
		if !roleReady {
			allReady = false
		}
	}

	// Update status
	ds.Status.TotalReplicas = totalReplicas
	ds.Status.ReadyReplicas = readyReplicas
	ds.Status.AvailableReplicas = availableReplicas
	ds.Status.RoleCount = int32(len(ds.Spec.Roles))
	ds.Status.RoleStatuses = roleStatuses
	ds.Status.ObservedGeneration = ds.Generation
	ds.Status.Selector = fmt.Sprintf("%s=%s", LabelServiceName, ds.Name)

	// Set conditions
	now := metav1.Now()
	if allReady {
		ds.Status.Conditions = []metav1.Condition{
			{
				Type:               scalerv1alpha1.DSConditionReady,
				Status:             metav1.ConditionTrue,
				Reason:             "AllRolesReady",
				Message:            "All roles are ready",
				LastTransitionTime: now,
			},
			{
				Type:               scalerv1alpha1.DSConditionRolesReady,
				Status:             metav1.ConditionTrue,
				Reason:             "AllRolesReady",
				Message:            fmt.Sprintf("%d/%d roles ready", len(roleStatuses), len(ds.Spec.Roles)),
				LastTransitionTime: now,
			},
		}
	} else {
		ds.Status.Conditions = []metav1.Condition{
			{
				Type:               scalerv1alpha1.DSConditionReady,
				Status:             metav1.ConditionFalse,
				Reason:             "RolesNotReady",
				Message:            "Not all roles are ready",
				LastTransitionTime: now,
			},
			{
				Type:               scalerv1alpha1.DSConditionProgressing,
				Status:             metav1.ConditionTrue,
				Reason:             "RolesProgressing",
				Message:            fmt.Sprintf("%d/%d replicas ready", readyReplicas, totalReplicas),
				LastTransitionTime: now,
			},
		}
	}

	return r.Status().Update(ctx, ds)
}

// cleanupResources cleans up resources owned by the DisaggregatedService.
func (r *DisaggregatedServiceReconciler) cleanupResources(ctx context.Context, ds *scalerv1alpha1.DisaggregatedService) error {
	logger := log.FromContext(ctx)
	logger.Info("Cleaning up resources for DisaggregatedService", "name", ds.Name)

	// Deployments and Services will be garbage collected via OwnerReferences
	// Add any additional cleanup logic here if needed

	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *DisaggregatedServiceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&scalerv1alpha1.DisaggregatedService{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Watches(
			&appsv1.Deployment{},
			handler.EnqueueRequestsFromMapFunc(r.findOwnerDisaggregatedService),
		).
		Complete(r)
}

// findOwnerDisaggregatedService finds the DisaggregatedService that owns a Deployment.
func (r *DisaggregatedServiceReconciler) findOwnerDisaggregatedService(ctx context.Context, obj client.Object) []reconcile.Request {
	deployment, ok := obj.(*appsv1.Deployment)
	if !ok {
		return nil
	}

	// Check if this deployment is managed by us
	if deployment.Labels[LabelManagedBy] != LabelManagedByValue {
		return nil
	}

	serviceName := deployment.Labels[LabelServiceName]
	if serviceName == "" {
		return nil
	}

	return []reconcile.Request{
		{
			NamespacedName: types.NamespacedName{
				Name:      serviceName,
				Namespace: deployment.Namespace,
			},
		},
	}
}

