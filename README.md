## App Pilot — Kubernetes GitOps Platform Operator

App Pilot is a Kubernetes platform operator that provides a higher-level abstraction over ArgoCD, enabling teams to deploy and manage applications declaratively using a custom resource (AppDeployment) instead of directly authoring ArgoCD Applications.

The operator acts as a lightweight control plane that reconciles application intent, enforces lifecycle rules, and exposes observable GitOps signals through Prometheus and Grafana.

## What App Pilot Does

- Introduces a custom Kubernetes resource (AppDeployment) to define application deployment intent in a simplified, platform-owned API
- Automatically creates and manages corresponding ArgoCD Applications, abstracting ArgoCD complexity from application teams
- Continuously reconciles desired vs actual state, keeping ArgoCD Application specs in sync (idempotent reconciliation)
- Propagates ArgoCD sync status and health state back to the custom resource via Kubernetes Conditions and Events
- Handles safe teardown of applications using Kubernetes finalizers to prevent orphaned resources
- Exposes Prometheus metrics for reconciliation activity, sync state, and health signals
- Provides Grafana dashboards to visualize GitOps behavior in real time (reconcile rate, sync status, health state, and last successful sync)