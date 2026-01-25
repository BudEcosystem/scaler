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

package algorithm

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"k8s.io/klog/v2"

	scalerv1alpha1 "github.com/BudEcosystem/scaler/api/scaler/v1alpha1"
	"github.com/BudEcosystem/scaler/pkg/types"
)

const (
	// GPUMemoryWeight is the weight for GPU memory in composite scoring.
	GPUMemoryWeight = 0.4

	// GPUComputeWeight is the weight for GPU compute in composite scoring.
	GPUComputeWeight = 0.3

	// RequestQueueWeight is the weight for request queue metrics.
	RequestQueueWeight = 0.3

	// DefaultScaleUpMargin is the margin for scale up decisions.
	DefaultScaleUpMargin = 0.1 // 10% above target triggers scale up

	// DefaultScaleDownMargin is the margin for scale down decisions.
	DefaultScaleDownMargin = 0.2 // 20% below target allows scale down

	// DefaultPredictionWeight is how much prediction influences the decision.
	DefaultPredictionWeight = 0.3
)

// BudScalerAlgorithm implements a custom GenAI-optimized scaling algorithm.
// It integrates GPU metrics, cost awareness, and predictions.
type BudScalerAlgorithm struct{}

// NewBudScalerAlgorithm creates a new BudScalerAlgorithm.
func NewBudScalerAlgorithm() *BudScalerAlgorithm {
	return &BudScalerAlgorithm{}
}

// GetAlgorithmType returns the algorithm type.
func (a *BudScalerAlgorithm) GetAlgorithmType() scalerv1alpha1.ScalingStrategyType {
	return scalerv1alpha1.BudScaler
}

// ComputeRecommendation calculates the recommended replica count.
// Priority order (highest to lowest):
// 1. Cost constraints - Hard ceiling (always wins)
// 2. Max replicas - Hard ceiling
// 3. Schedule hint - Dynamic floor (during active period)
// 4. Min replicas - Static floor
// 5. Metrics/GPU/Prediction - Calculate desired
func (a *BudScalerAlgorithm) ComputeRecommendation(ctx context.Context, request ScalingRequest) (*ScalingRecommendation, error) {
	if request.Scaler == nil {
		return nil, fmt.Errorf("scaler is required")
	}

	if len(request.Scaler.Spec.MetricsSources) == 0 {
		return nil, fmt.Errorf("at least one metric source is required")
	}

	sctx := request.ScalingContext
	if sctx == nil {
		return nil, fmt.Errorf("scaling context is required")
	}

	// Initialize recommendation
	rec := &ScalingRecommendation{
		DesiredReplicas: request.CurrentReplicas,
		Timestamp:       time.Now(),
		ScaleDirection:  NoScale,
		Confidence:      1.0,
	}

	// Step 1: Calculate metric-based recommendation
	metricRec, err := a.calculateMetricBasedRecommendation(request, sctx)
	if err != nil {
		klog.V(4).InfoS("Failed to calculate metric-based recommendation", "error", err)
		metricRec = request.CurrentReplicas
	}

	// Step 2: Calculate GPU-based recommendation if enabled (can only increase)
	gpuRec := metricRec
	if request.Scaler.Spec.GPUConfig != nil && request.Scaler.Spec.GPUConfig.Enabled && request.GPUMetrics != nil {
		gpuCalc := a.calculateGPUBasedRecommendation(request, sctx)
		// GPU can only increase, not decrease
		if gpuCalc > metricRec {
			gpuRec = gpuCalc
		}
	}

	// Step 3: Apply prediction adjustment if enabled (but NOT for schedule hints)
	predRec := gpuRec
	if request.Scaler.Spec.PredictionConfig != nil &&
		request.Scaler.Spec.PredictionConfig.Enabled &&
		request.PredictionData != nil &&
		!request.PredictionData.IsScheduleHint {
		// Only apply ML prediction blending for non-schedule-hint predictions
		predRec = a.applyPredictionAdjustment(gpuRec, request)
	}

	// Step 4: Apply schedule hint as FLOOR (can only increase, not decrease)
	floorRec := predRec
	if request.PredictionData != nil && request.PredictionData.IsScheduleHint {
		scheduleFloor := request.PredictionData.PredictedReplicas
		if predRec < scheduleFloor {
			floorRec = scheduleFloor
			klog.V(4).InfoS("Schedule hint floor applied",
				"metricRec", metricRec,
				"predRec", predRec,
				"scheduleFloor", scheduleFloor,
				"floorRec", floorRec,
				"hint", request.PredictionData.ScheduleHintName)
		}
	}

	// Step 5: Apply cost constraints (CEILING - always wins, highest priority)
	costRec := floorRec
	if request.Scaler.Spec.CostConfig != nil && request.CostMetrics != nil {
		costRec = a.applyCostConstraints(floorRec, request)
		if costRec < floorRec {
			klog.V(4).InfoS("Cost constraint capped replicas",
				"beforeCost", floorRec,
				"afterCost", costRec)
		}
	}

	// Step 6: Apply min/max constraints
	rec.DesiredReplicas = a.applyConstraints(costRec, sctx.GetMinReplicas(), sctx.GetMaxReplicas())

	// Step 6.5: Handle scale-to-zero with grace period
	if sctx.GetScaleToZero() && rec.DesiredReplicas == 0 && request.CurrentReplicas > 0 {
		gracePeriod := sctx.GetScaleToZeroGrace()
		if request.ZeroDemandSince != nil {
			elapsed := time.Since(*request.ZeroDemandSince)
			if elapsed < gracePeriod {
				// Not enough time at zero demand, keep at 1
				rec.DesiredReplicas = 1
				rec.Reason = fmt.Sprintf("Scale-to-zero grace period: %v remaining", gracePeriod-elapsed)
			}
		} else {
			// First detection of zero demand, keep at 1 and start tracking
			rec.DesiredReplicas = 1
			rec.Reason = "Zero demand detected, starting grace period"
		}
	}

	// Step 6.6: Apply activation scale when scaling from zero
	if request.CurrentReplicas == 0 && rec.DesiredReplicas > 0 {
		activationScale := sctx.GetActivationScale()
		if activationScale > rec.DesiredReplicas {
			rec.DesiredReplicas = activationScale
			rec.Reason = fmt.Sprintf("Scaling from zero to activation scale %d", activationScale)
		}
	}

	// Step 7: Apply scaling policies (limit rate of change)
	if rec.DesiredReplicas > request.CurrentReplicas {
		rec.DesiredReplicas = ApplyScaleUpPolicies(request.CurrentReplicas, rec.DesiredReplicas, sctx)
	} else if rec.DesiredReplicas < request.CurrentReplicas {
		rec.DesiredReplicas = ApplyScaleDownPolicies(request.CurrentReplicas, rec.DesiredReplicas, sctx)
	}

	// Step 7.5: Apply starting pods gate (prevent scale-up if too many pods starting)
	if rec.DesiredReplicas > request.CurrentReplicas {
		maxStartingPods := sctx.GetMaxStartingPods()
		maxStartingPodPercent := sctx.GetMaxStartingPodPercent()
		bypassOnPanic := sctx.GetBypassGateOnPanic()

		// Check if gate should apply (bypass if in panic mode and configured to do so)
		shouldApplyGate := !bypassOnPanic || !rec.InPanicMode

		if shouldApplyGate && ShouldGateScaleUp(request.ReadyPodCount, request.StartingPodCount, maxStartingPods, maxStartingPodPercent) {
			klog.V(4).InfoS("Scale-up gated due to starting pods",
				"startingPods", request.StartingPodCount,
				"readyPods", request.ReadyPodCount,
				"maxStartingPods", maxStartingPods,
				"maxStartingPodPercent", maxStartingPodPercent,
				"desiredReplicas", rec.DesiredReplicas,
				"currentReplicas", request.CurrentReplicas)
			rec.DesiredReplicas = request.CurrentReplicas
		}
	}

	// Step 8: Apply stabilization
	rec.DesiredReplicas = a.applyStabilization(rec.DesiredReplicas, request, sctx)

	// Determine scale direction and reason
	a.setRecommendationDetails(rec, request)

	return rec, nil
}

// calculateMetricBasedRecommendation calculates desired replicas based on metrics.
func (a *BudScalerAlgorithm) calculateMetricBasedRecommendation(request ScalingRequest, sctx ScalingContextProvider) (int32, error) {
	var maxDesired int32 = 0

	// Calculate effective replicas considering starting pods.
	// This helps prevent over-scaling when pods are still starting.
	startingPodWeight := sctx.GetStartingPodWeight()
	effectiveReplicas := CalculateEffectiveReplicas(
		request.ReadyPodCount,
		request.StartingPodCount,
		startingPodWeight,
	)

	// Use effective replicas as baseline for scale-up calculations.
	// This treats starting pods as partial capacity already committed.
	baselineReplicas := int32(math.Ceil(effectiveReplicas))
	if baselineReplicas < 1 {
		baselineReplicas = 1
	}

	klog.V(5).InfoS("Effective capacity calculation",
		"readyPods", request.ReadyPodCount,
		"startingPods", request.StartingPodCount,
		"startingPodWeight", startingPodWeight,
		"effectiveReplicas", effectiveReplicas,
		"baselineReplicas", baselineReplicas,
		"currentReplicas", request.CurrentReplicas)

	for _, source := range request.Scaler.Spec.MetricsSources {
		snapshot, exists := request.MetricSnapshots[source.TargetMetric]
		if !exists || snapshot == nil {
			continue
		}

		targetValue, err := strconv.ParseFloat(source.TargetValue, 64)
		if err != nil {
			continue
		}

		currentValue := snapshot.Average
		if targetValue <= 0 {
			continue
		}

		// Handle zero/near-zero metric value: scale to minimum
		// This indicates no load, so we should scale down aggressively
		if currentValue <= 0 {
			klog.V(4).InfoS("Metric value is zero, recommending minReplicas",
				"metric", source.TargetMetric,
				"currentValue", currentValue,
				"minReplicas", sctx.GetMinReplicas())
			// Use minReplicas as the desired, but still track it for comparison
			if sctx.GetMinReplicas() > maxDesired {
				maxDesired = sctx.GetMinReplicas()
			}
			continue
		}

		// For scale-up decisions, use effective replicas as baseline
		// to account for capacity already "paid for" but not yet ready
		replicasForCalc := request.CurrentReplicas
		ratio := currentValue / targetValue
		if ratio > 1.0 && baselineReplicas > request.CurrentReplicas {
			// When scaling up and we have starting pods, use effective capacity
			replicasForCalc = baselineReplicas
		}

		// Calculate desired replicas with BudScaler-specific logic
		desired := a.calculateDesiredForMetric(currentValue, targetValue, replicasForCalc, sctx)

		if desired > maxDesired {
			maxDesired = desired
		}
	}

	if maxDesired == 0 {
		return request.CurrentReplicas, nil
	}

	return maxDesired, nil
}

// calculateDesiredForMetric calculates desired replicas for a single metric.
func (a *BudScalerAlgorithm) calculateDesiredForMetric(currentValue, targetValue float64, currentReplicas int32, sctx ScalingContextProvider) int32 {
	ratio := currentValue / targetValue
	tolerance := sctx.GetTolerance() / 100

	// Check if within tolerance
	if math.Abs(ratio-1.0) < tolerance {
		return currentReplicas
	}

	// Use a smoothed scaling formula to avoid aggressive scaling
	// Formula: desired = current * (1 + alpha * (ratio - 1))
	// where alpha is a dampening factor (0.5-1.0)
	alpha := 0.7 // Dampening factor

	if ratio > 1.0 {
		// Scale up - be more responsive
		alpha = 0.8
	} else {
		// Scale down - be more conservative
		alpha = 0.5
	}

	desiredFloat := float64(currentReplicas) * (1 + alpha*(ratio-1))

	// Use different rounding for scale-up vs scale-down
	// Scale-up: use Ceil to ensure we have enough capacity
	// Scale-down: use Round to allow more gradual scale-down (enables 2→1)
	var desired int32
	if ratio > 1.0 {
		desired = int32(math.Ceil(desiredFloat))
	} else {
		// For scale-down, use Round instead of Ceil to allow reaching minReplicas
		// This allows 1.25 to round to 1 instead of ceiling to 2
		desired = int32(math.Round(desiredFloat))
	}

	// Apply rate limits
	if desired > currentReplicas {
		maxUp := sctx.GetScaleUpRate()
		if maxUp <= 0 {
			maxUp = DefaultMaxScaleUpRate
		}
		maxDesired := int32(math.Ceil(float64(currentReplicas) * maxUp))
		if desired > maxDesired {
			desired = maxDesired
		}
	} else if desired < currentReplicas {
		maxDown := sctx.GetScaleDownRate()
		if maxDown <= 0 {
			maxDown = DefaultMaxScaleDownRate
		}
		minDesired := int32(math.Floor(float64(currentReplicas) * maxDown))
		if minDesired < 1 {
			minDesired = 1
		}
		if desired < minDesired {
			desired = minDesired
		}
	}

	// Apply minimum based on scale-to-zero configuration
	minAllowed := int32(1)
	if sctx.GetScaleToZero() && sctx.GetMinReplicas() == 0 {
		minAllowed = 0
	}
	if desired < minAllowed {
		desired = minAllowed
	}

	return desired
}

// calculateGPUBasedRecommendation adjusts recommendation based on GPU metrics.
func (a *BudScalerAlgorithm) calculateGPUBasedRecommendation(request ScalingRequest, sctx ScalingContextProvider) int32 {
	gpu := request.GPUMetrics
	gpuConfig := request.Scaler.Spec.GPUConfig

	if gpu == nil || gpuConfig == nil {
		return request.CurrentReplicas
	}

	// Calculate utilization ratios (how much above/below threshold)
	memoryRatio := 1.0
	computeRatio := 1.0

	// Memory utilization ratio: util / threshold
	// If util=87.5% and threshold=70%, ratio = 1.25 (need more replicas)
	if gpuConfig.GPUMemoryThreshold != nil && *gpuConfig.GPUMemoryThreshold > 0 {
		memoryRatio = gpu.MemoryUtilization / float64(*gpuConfig.GPUMemoryThreshold)
	}

	// Compute utilization ratio: util / threshold
	// If util=90% and threshold=80%, ratio = 1.125 (need more replicas)
	if gpuConfig.GPUComputeThreshold != nil && *gpuConfig.GPUComputeThreshold > 0 {
		computeRatio = gpu.ComputeUtilization / float64(*gpuConfig.GPUComputeThreshold)
	}

	// Take the max of the two ratios (scale based on most overloaded dimension)
	ratio := math.Max(memoryRatio, computeRatio)

	klog.V(4).InfoS("GPU recommendation calculation",
		"memoryUtil", gpu.MemoryUtilization,
		"computeUtil", gpu.ComputeUtilization,
		"memoryRatio", memoryRatio,
		"computeRatio", computeRatio,
		"ratio", ratio,
		"currentReplicas", request.CurrentReplicas)

	// Calculate desired replicas
	desiredFloat := float64(request.CurrentReplicas) * ratio
	desired := int32(math.Ceil(desiredFloat))

	// Apply minimum based on scale-to-zero configuration
	minAllowed := int32(1)
	if sctx.GetScaleToZero() && sctx.GetMinReplicas() == 0 {
		minAllowed = 0
	}
	if desired < minAllowed {
		desired = minAllowed
	}

	return desired
}

// applyCostConstraints applies cost budget constraints.
func (a *BudScalerAlgorithm) applyCostConstraints(desired int32, request ScalingRequest) int32 {
	costConfig := request.Scaler.Spec.CostConfig
	costMetrics := request.CostMetrics

	if costConfig == nil || costMetrics == nil {
		return desired
	}

	// Check if currently over budget - need to scale down
	if costMetrics.CurrentCostPerHour > costMetrics.BudgetPerHour && costMetrics.PerReplicaCostPerHour > 0 {
		// Calculate max replicas within budget
		maxReplicasInBudget := int32(costMetrics.BudgetPerHour / costMetrics.PerReplicaCostPerHour)
		if maxReplicasInBudget < 1 {
			maxReplicasInBudget = 1 // At minimum, keep 1 replica
		}
		if maxReplicasInBudget < desired {
			klog.InfoS("Over budget, constraining to max affordable replicas",
				"currentCost", costMetrics.CurrentCostPerHour,
				"budget", costMetrics.BudgetPerHour,
				"currentReplicas", request.CurrentReplicas,
				"maxAffordable", maxReplicasInBudget)
			return maxReplicasInBudget
		}
	}

	// Check if scaling up would exceed budget
	if desired > request.CurrentReplicas {
		additionalReplicas := desired - request.CurrentReplicas
		additionalCost := float64(additionalReplicas) * costMetrics.PerReplicaCostPerHour

		if costMetrics.CurrentCostPerHour+additionalCost > costMetrics.BudgetPerHour {
			// Calculate max affordable replicas
			availableBudget := costMetrics.BudgetPerHour - costMetrics.CurrentCostPerHour
			if availableBudget > 0 && costMetrics.PerReplicaCostPerHour > 0 {
				maxAdditional := int32(availableBudget / costMetrics.PerReplicaCostPerHour)
				constrainedDesired := request.CurrentReplicas + maxAdditional
				if constrainedDesired < desired {
					klog.InfoS("Constraining scale up due to budget",
						"originalDesired", desired,
						"constrainedDesired", constrainedDesired,
						"budget", costMetrics.BudgetPerHour)
					return constrainedDesired
				}
			} else {
				// No budget for additional replicas
				klog.InfoS("No budget for additional replicas", "desired", desired)
				return request.CurrentReplicas
			}
		}
	}

	return desired
}

// applyPredictionAdjustment adjusts recommendation based on predictions.
func (a *BudScalerAlgorithm) applyPredictionAdjustment(desired int32, request ScalingRequest) int32 {
	pred := request.PredictionData
	if pred == nil {
		return desired
	}

	// If prediction confidence is low, ignore it
	if pred.Confidence < 0.7 {
		return desired
	}

	// Use prediction to pre-scale
	predictedReplicas := pred.PredictedReplicas
	if predictedReplicas <= 0 {
		return desired
	}

	// Weighted average of current decision and prediction
	weight := DefaultPredictionWeight * pred.Confidence
	adjustedFloat := float64(desired)*(1-weight) + float64(predictedReplicas)*weight
	adjusted := int32(math.Round(adjustedFloat))

	if adjusted < 0 {
		adjusted = 0
	}

	klog.V(5).InfoS("Applied prediction adjustment",
		"desired", desired,
		"predicted", predictedReplicas,
		"adjusted", adjusted,
		"confidence", pred.Confidence)

	return adjusted
}

// applyConstraints applies min/max constraints.
func (a *BudScalerAlgorithm) applyConstraints(desired, min, max int32) int32 {
	if desired < min {
		return min
	}
	if desired > max {
		return max
	}
	return desired
}

// applyStabilization applies stabilization windows.
func (a *BudScalerAlgorithm) applyStabilization(desired int32, request ScalingRequest, sctx ScalingContextProvider) int32 {
	if request.LastScaleTime == nil {
		return desired
	}

	elapsed := time.Since(*request.LastScaleTime)

	if desired > request.CurrentReplicas {
		stabilization := time.Duration(sctx.GetScaleUpStabilizationSeconds()) * time.Second
		if elapsed < stabilization {
			return request.CurrentReplicas
		}
	} else if desired < request.CurrentReplicas {
		stabilization := time.Duration(sctx.GetScaleDownStabilizationSeconds()) * time.Second
		if elapsed < stabilization {
			return request.CurrentReplicas
		}
	}

	return desired
}

// setRecommendationDetails sets the recommendation details.
func (a *BudScalerAlgorithm) setRecommendationDetails(rec *ScalingRecommendation, request ScalingRequest) {
	// Find the primary metric
	var primaryMetric string
	var primaryValue, primaryTarget float64

	for _, source := range request.Scaler.Spec.MetricsSources {
		if snapshot, exists := request.MetricSnapshots[source.TargetMetric]; exists && snapshot != nil {
			primaryMetric = source.TargetMetric
			primaryValue = snapshot.Average
			if tv, err := strconv.ParseFloat(source.TargetValue, 64); err == nil {
				primaryTarget = tv
			}
			break
		}
	}

	rec.MetricUsed = primaryMetric
	rec.CurrentMetricValue = primaryValue
	rec.TargetMetricValue = primaryTarget

	if rec.DesiredReplicas > request.CurrentReplicas {
		rec.ScaleDirection = ScaleUp
		rec.Reason = fmt.Sprintf("BudScaler: Scaling up from %d to %d replicas",
			request.CurrentReplicas, rec.DesiredReplicas)
	} else if rec.DesiredReplicas < request.CurrentReplicas {
		rec.ScaleDirection = ScaleDown
		rec.Reason = fmt.Sprintf("BudScaler: Scaling down from %d to %d replicas",
			request.CurrentReplicas, rec.DesiredReplicas)
	} else {
		rec.Reason = fmt.Sprintf("BudScaler: No scaling needed at %d replicas", request.CurrentReplicas)
	}

	// Add schedule hint info if active
	if request.PredictionData != nil && request.PredictionData.IsScheduleHint {
		rec.Reason += fmt.Sprintf(" [schedule hint '%s' floor: %d]",
			request.PredictionData.ScheduleHintName,
			request.PredictionData.PredictedReplicas)
	}

	// Add GPU info if available
	if request.GPUMetrics != nil {
		rec.Reason += fmt.Sprintf(" (GPU mem: %.1f%%, compute: %.1f%%)",
			request.GPUMetrics.MemoryUtilization,
			request.GPUMetrics.ComputeUtilization)
	}

	// Add cost info if available
	if request.CostMetrics != nil && request.CostMetrics.BudgetPerHour > 0 {
		usage := (request.CostMetrics.CurrentCostPerHour / request.CostMetrics.BudgetPerHour) * 100
		rec.Reason += fmt.Sprintf(" (budget usage: %.1f%%)", usage)
	}
}

// CalculateReplicasForLoad calculates replicas needed for a given load.
// This is useful for prediction-based pre-scaling.
func (a *BudScalerAlgorithm) CalculateReplicasForLoad(
	predictedLoad float64,
	capacityPerReplica float64,
	minReplicas, maxReplicas int32,
) int32 {
	if capacityPerReplica <= 0 {
		return minReplicas
	}

	desired := int32(math.Ceil(predictedLoad / capacityPerReplica))

	if desired < minReplicas {
		return minReplicas
	}
	if desired > maxReplicas {
		return maxReplicas
	}

	return desired
}

// CalculateOptimalReplicas calculates optimal replicas considering all factors.
func (a *BudScalerAlgorithm) CalculateOptimalReplicas(
	metricValue, targetValue float64,
	gpuMetrics *types.GPUMetrics,
	gpuMemoryThreshold, gpuComputeThreshold int32,
	currentReplicas, minReplicas, maxReplicas int32,
) int32 {
	// Base calculation from metric
	if targetValue <= 0 {
		return currentReplicas
	}

	ratio := metricValue / targetValue
	baseDesired := int32(math.Ceil(float64(currentReplicas) * ratio))

	// Adjust for GPU if available
	if gpuMetrics != nil {
		gpuFactor := 1.0

		if gpuMemoryThreshold > 0 {
			memRatio := gpuMetrics.MemoryUtilization / float64(gpuMemoryThreshold)
			if memRatio > 1.0 {
				gpuFactor = math.Max(gpuFactor, memRatio)
			}
		}

		if gpuComputeThreshold > 0 {
			computeRatio := gpuMetrics.ComputeUtilization / float64(gpuComputeThreshold)
			if computeRatio > 1.0 {
				gpuFactor = math.Max(gpuFactor, computeRatio)
			}
		}

		if gpuFactor > 1.0 {
			baseDesired = int32(math.Ceil(float64(baseDesired) * gpuFactor))
		}
	}

	// Apply constraints
	if baseDesired < minReplicas {
		return minReplicas
	}
	if baseDesired > maxReplicas {
		return maxReplicas
	}

	return baseDesired
}
