/*
Copyright 2026.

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

package controller

import (
	"context"
	"reflect"
	"time"

	pilotv1alpha1 "github.com/dhimanAbhi/app-pilot-operator/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

const appFinalizer = "app-pilot.dev/finalizer"

var (
	reconcileTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "app_pilot_reconcile_total",
			Help: "Total number of AppDeployment reconciliations",
		},
	)

	appSyncedGauge = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "app_pilot_app_synced",
			Help: "Whether AppDeployment is synced via ArgoCD (1 = synced)",
		},
		[]string{"name", "namespace"},
	)

	appHealthGauge = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "app_pilot_app_healthy",
			Help: "Whether AppDeployment is healthy via ArgoCD (1 = healthy)",
		},
		[]string{"name", "namespace"},
	)

	appLastSyncTimestamp = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "app_pilot_last_sync_timestamp",
			Help: "Unix timestamp of last successful ArgoCD sync",
		},
		[]string{"name", "namespace"},
	)

	argoAppGVK = schema.GroupVersionKind{
		Group:   "argoproj.io",
		Version: "v1alpha1",
		Kind:    "Application",
	}
)

func init() {
	metrics.Registry.MustRegister(
		reconcileTotal,
		appSyncedGauge,
		appHealthGauge,
		appLastSyncTimestamp,
	)
}

// AppDeploymentReconciler reconciles a AppDeployment object
type AppDeploymentReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=pilot.platform.dev,resources=appdeployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=pilot.platform.dev,resources=appdeployments/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=pilot.platform.dev,resources=appdeployments/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// TODO(user): Modify the Reconcile function to compare the state specified by
// the AppDeployment object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.22.4/pkg/reconcile
func (r *AppDeploymentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	reconcileTotal.Inc()

	var app pilotv1alpha1.AppDeployment
	if err := r.Get(ctx, req.NamespacedName, &app); err != nil {
		if apierrors.IsNotFound(err) {
			log.V(1).Info("AppDeployment resource not found, ignoring since object must be deleted")
			return ctrl.Result{}, nil
		}
		log.Error(err, "Failed to get AppDeployment")
		return ctrl.Result{}, err
	}

	log.Info("Reconciling AppDeployment", "name", app.Name, "namespace", app.Namespace)

	if app.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(&app, appFinalizer) {
			controllerutil.AddFinalizer(&app, appFinalizer)
			if err := r.Update(ctx, &app); err != nil {
				return ctrl.Result{}, err
			}
		}
	} else {
		argo := &unstructured.Unstructured{}
		argo.SetGroupVersionKind(argoAppGVK)

		if err := r.Get(ctx, client.ObjectKey{
			Name:      app.Name,
			Namespace: "argocd",
		}, argo); err == nil {
			_ = r.Delete(ctx, argo)
		}

		controllerutil.RemoveFinalizer(&app, appFinalizer)
		_ = r.Update(ctx, &app)
		return ctrl.Result{}, nil
	}

	if app.Spec.Git.RepoURL == "" || app.Spec.Git.Path == "" {
		meta.SetStatusCondition(&app.Status.Conditions, metav1.Condition{
			Type:    "InvalidSpec",
			Status:  metav1.ConditionTrue,
			Reason:  "MissingGitConfig",
			Message: "spec.git.repoURL and spec.git.path are required",
		})
		_ = r.Status().Update(ctx, &app)
		return ctrl.Result{}, nil
	}

	desired := desiredArgoApplication(&app)
	desired.SetGroupVersionKind(argoAppGVK)

	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(argoAppGVK)

	err := r.Get(ctx, client.ObjectKey{
		Name:      desired.GetName(),
		Namespace: desired.GetNamespace(),
	}, existing)

	if apierrors.IsNotFound(err) {
		log.Info("Creating ArgoCD Application", "name", desired.GetName())

		if err := r.Create(ctx, desired); err != nil {
			log.Error(err, "Failed to create ArgoCD Application")
			return ctrl.Result{}, err
		}

		r.Recorder.Event(
			&app,
			"Normal",
			"ArgoApplicationCreated",
			"ArgoCD Application created successfully",
		)

	} else if err != nil {
		log.Error(err, "Failed to get ArgoCD Application")
		return ctrl.Result{}, err
	}

	if !reflect.DeepEqual(
		existing.Object["spec"],
		desired.Object["spec"],
	) {
		log.Info("Updating ArgoCD Application", "name", app.Name)

		existing.Object["spec"] = desired.Object["spec"]
		if err := r.Update(ctx, existing); err != nil {
			return ctrl.Result{}, err
		}

		r.Recorder.Event(
			&app,
			"Normal",
			"ArgoApplicationUpdated",
			"ArgoCD Application updated due to spec change",
		)
	}

	syncStatus, healthStatus := extractArgoStatus(existing)

	appSyncedGauge.WithLabelValues(app.Name, app.Namespace).
		Set(boolToFloat(syncStatus == "Synced"))

	appHealthGauge.WithLabelValues(app.Name, app.Namespace).
		Set(boolToFloat(healthStatus == "Healthy"))

	if syncStatus == "Synced" {
		appLastSyncTimestamp.WithLabelValues(app.Name, app.Namespace).
			Set(float64(time.Now().Unix()))
	}

	meta.SetStatusCondition(&app.Status.Conditions, metav1.Condition{
		Type:               "Synced",
		Status:             conditionStatusFromSync(syncStatus),
		Reason:             "ArgoCDSync",
		Message:            "ArgoCD sync status: " + syncStatus,
		ObservedGeneration: app.Generation,
		LastTransitionTime: metav1.Now(),
	})

	meta.SetStatusCondition(&app.Status.Conditions, metav1.Condition{
		Type:               "Healthy",
		Status:             conditionStatusFromHealth(healthStatus),
		Reason:             "ArgoCDHealth",
		Message:            "ArgoCD health status: " + healthStatus,
		ObservedGeneration: app.Generation,
		LastTransitionTime: metav1.Now(),
	})

	if healthStatus == "Degraded" {
		r.Recorder.Event(
			&app,
			"Warning",
			"ApplicationUnhealthy",
			"ArgoCD reports application as unhealthy",
		)
	}

	_ = r.Status().Update(ctx, &app)

	appSyncedGauge.WithLabelValues(app.Name, app.Namespace).
		Set(boolToFloat(syncStatus == "Synced"))

	return ctrl.Result{}, nil
}

func (r *AppDeploymentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&pilotv1alpha1.AppDeployment{}).
		Named("appdeployment").
		Complete(r)
}

func desiredArgoApplication(app *pilotv1alpha1.AppDeployment) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata": map[string]interface{}{
				"name":      app.Name,
				"namespace": "argocd",
				"labels": map[string]interface{}{
					"app-pilot.dev/owner":     app.Name,
					"app-pilot.dev/namespace": app.Namespace,
				},
			},
			"spec": map[string]interface{}{
				"project": "default",
				"source": map[string]interface{}{
					"repoURL":        app.Spec.Git.RepoURL,
					"path":           app.Spec.Git.Path,
					"targetRevision": defaultRevision(app),
				},
				"destination": map[string]interface{}{
					"server":    "https://kubernetes.default.svc",
					"namespace": app.Namespace,
				},
				"syncPolicy": map[string]interface{}{
					"automated": map[string]interface{}{
						"prune":    true,
						"selfHeal": true,
					},
				},
			},
		},
	}
}

func defaultRevision(app *pilotv1alpha1.AppDeployment) string {
	if app.Spec.Git.Revision != "" {
		return app.Spec.Git.Revision
	}
	return "main"
}

func extractArgoStatus(app *unstructured.Unstructured) (sync, health string) {
	status, found, _ := unstructured.NestedMap(app.Object, "status")
	if !found {
		return "Unknown", "Unknown"
	}

	if s, found, _ := unstructured.NestedString(status, "sync", "status"); found {
		sync = s
	} else {
		sync = "Unknown"
	}

	if h, found, _ := unstructured.NestedString(status, "health", "status"); found {
		health = h
	} else {
		health = "Unknown"
	}

	return
}

func boolToFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func conditionStatusFromSync(sync string) metav1.ConditionStatus {
	switch sync {
	case "Synced":
		return metav1.ConditionTrue
	case "OutOfSync":
		return metav1.ConditionFalse
	default:
		return metav1.ConditionUnknown
	}
}

func conditionStatusFromHealth(health string) metav1.ConditionStatus {
	switch health {
	case "Healthy":
		return metav1.ConditionTrue
	case "Degraded":
		return metav1.ConditionFalse
	default:
		return metav1.ConditionUnknown
	}
}
