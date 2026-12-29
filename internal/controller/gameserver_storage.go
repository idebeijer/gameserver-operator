package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	gamesv1alpha1 "github.com/idebeijer/gameserver-operator/api/v1alpha1"
	"github.com/idebeijer/gameserver-operator/pkg/specs"
)

// Reasons of the StorageSynced condition, documented on GameServerStatus.Conditions.
const (
	reasonStorageSynced     = "Synced"
	reasonChangeUnsupported = "ChangeUnsupported"
	reasonExpansionFailed   = "ExpansionFailed"
)

// +kubebuilder:rbac:groups=core,resources=persistentvolumeclaims,verbs=get;list;watch;patch

// reconcileStorage returns the volume claim template to apply to gs's
// StatefulSet and the StorageSynced condition that describes the outcome.
//
// The API server rejects any change to an existing StatefulSet's claim template,
// and with it every other change in the same apply. So once the StatefulSet
// exists its template is kept, and a larger spec.storage.size is applied by
// expanding the pod's claim in place. Any other storage change is reported, not
// applied, so it never blocks the rest of the spec or drops a world's data.
func (r *GameServerReconciler) reconcileStorage(ctx context.Context, gs *gamesv1alpha1.GameServer) (*specs.VolumeClaimTemplate, metav1.Condition, error) {
	desired := specs.DesiredLinuxGSMVolumeClaimTemplate(gs)

	sts := &appsv1.StatefulSet{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(gs), sts); apierrors.IsNotFound(err) {
		return desired, storageSynced(desired), nil
	} else if err != nil {
		return nil, metav1.Condition{}, err
	}

	current := specs.LinuxGSMVolumeClaimTemplateOf(sts)
	switch {
	case current == nil && desired == nil:
		return nil, storageSynced(nil), nil
	case current == nil:
		return nil, changeUnsupported("Storage is enabled, but the StatefulSet was created without it. " +
			"Delete the StatefulSet to have it recreated with storage"), nil
	case desired == nil:
		return current, changeUnsupported("Storage is disabled, but the StatefulSet was created with it. " +
			"Delete the StatefulSet to have it recreated without storage; its PersistentVolumeClaim is kept"), nil
	case ptr.Deref(current.StorageClassName, "") != ptr.Deref(desired.StorageClassName, ""):
		return current, changeUnsupported(fmt.Sprintf("Storage class %q differs from %q the volume was created with. "+
			"Changing it needs the StatefulSet and its PersistentVolumeClaim deleted, which deletes the world data",
			ptr.Deref(desired.StorageClassName, ""), ptr.Deref(current.StorageClassName, ""))), nil
	}

	// A claim is created at the template's size and only grows, so before the
	// pod's claim exists the template's size is the volume's size.
	claim := &corev1.PersistentVolumeClaim{}
	claimKey := types.NamespacedName{Namespace: gs.Namespace, Name: specs.DataVolumeName + "-" + gs.Name + "-0"}
	have := current.Size
	if err := r.Get(ctx, claimKey, claim); apierrors.IsNotFound(err) {
		claim = nil
	} else if err != nil {
		return nil, metav1.Condition{}, err
	} else {
		have = claim.Spec.Resources.Requests[corev1.ResourceStorage]
	}

	switch have.Cmp(desired.Size) {
	case 1:
		return current, changeUnsupported(fmt.Sprintf("Storage size %s is smaller than the volume's %s, and volumes cannot shrink",
			desired.Size.String(), have.String())), nil
	case 0:
		return current, storageSynced(desired), nil
	}
	if claim == nil {
		// No pod has run yet: the claim it gets is expanded on a later reconcile.
		return current, storageSynced(desired), nil
	}

	patch := client.MergeFrom(claim.DeepCopy())
	claim.Spec.Resources.Requests[corev1.ResourceStorage] = desired.Size
	if err := r.Patch(ctx, claim, patch); apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
		return current, metav1.Condition{
			Type:    gamesv1alpha1.ConditionStorageSynced,
			Status:  metav1.ConditionFalse,
			Reason:  reasonExpansionFailed,
			Message: err.Error(),
		}, nil
	} else if err != nil {
		return nil, metav1.Condition{}, err
	}
	logf.FromContext(ctx).Info("Expanded PersistentVolumeClaim", "name", claim.Name, "size", desired.Size.String())
	return current, storageSynced(desired), nil
}

func storageSynced(claim *specs.VolumeClaimTemplate) metav1.Condition {
	msg := "Storage is disabled"
	if claim != nil {
		msg = "Storage requests " + claim.Size.String()
	}
	return metav1.Condition{
		Type:    gamesv1alpha1.ConditionStorageSynced,
		Status:  metav1.ConditionTrue,
		Reason:  reasonStorageSynced,
		Message: msg,
	}
}

func changeUnsupported(msg string) metav1.Condition {
	return metav1.Condition{
		Type:    gamesv1alpha1.ConditionStorageSynced,
		Status:  metav1.ConditionFalse,
		Reason:  reasonChangeUnsupported,
		Message: msg,
	}
}
