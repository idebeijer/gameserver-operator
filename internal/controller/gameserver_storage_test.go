package controller

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gamesv1alpha1 "github.com/idebeijer/gameserver-operator/api/v1alpha1"
)

// The condition's reasons are spelled out rather than taken from the code:
// users and tooling match on these strings, so a rename must fail a spec.
var _ = Describe("GameServer storage", func() {
	const initialSize = "5Gi"

	storageSpec := func(class string) gamesv1alpha1.GameServerSpec {
		return gamesv1alpha1.GameServerSpec{
			Storage: &gamesv1alpha1.StorageSpec{Enabled: new(true), Size: initialSize, StorageClassName: new(class)},
		}
	}

	It("reports storage as synced", func(ctx SpecContext) {
		key := createGameServer(ctx, gamesv1alpha1.GameServerSpec{})

		reconcileGameServer(ctx, key)

		Expect(storageCondition(ctx, key)).To(HaveField("Status", metav1.ConditionTrue))
	})

	It("expands the claim when storage.size grows", func(ctx SpecContext) {
		class := createStorageClass(ctx, true)
		key := createGameServer(ctx, storageSpec(class))
		reconcileGameServer(ctx, key)
		createClaim(ctx, key, initialSize, class)

		patchGameServer(ctx, key, `{"spec":{"storage":{"size":"8Gi"}}}`)
		reconcileGameServer(ctx, key)

		Expect(claimSize(ctx, key)).To(Equal("8Gi"))
		Expect(claimTemplateSize(ctx, key)).To(Equal(initialSize), "a claim template cannot change")
		Expect(storageCondition(ctx, key)).To(HaveField("Status", metav1.ConditionTrue))
	})

	It("reports a storage class that cannot expand the claim", func(ctx SpecContext) {
		class := createStorageClass(ctx, false)
		key := createGameServer(ctx, storageSpec(class))
		reconcileGameServer(ctx, key)
		createClaim(ctx, key, initialSize, class)

		patchGameServer(ctx, key, `{"spec":{"storage":{"size":"8Gi"}}}`)
		reconcileGameServer(ctx, key)

		Expect(claimSize(ctx, key)).To(Equal(initialSize))
		Expect(storageCondition(ctx, key)).To(SatisfyAll(
			HaveField("Status", metav1.ConditionFalse),
			HaveField("Reason", "ExpansionFailed"),
		))
	})

	It("does not shrink the claim when storage.size shrinks", func(ctx SpecContext) {
		class := createStorageClass(ctx, true)
		key := createGameServer(ctx, storageSpec(class))
		reconcileGameServer(ctx, key)
		createClaim(ctx, key, initialSize, class)

		patchGameServer(ctx, key, `{"spec":{"storage":{"size":"2Gi"}}}`)
		reconcileGameServer(ctx, key)

		Expect(claimSize(ctx, key)).To(Equal(initialSize))
		Expect(storageCondition(ctx, key)).To(SatisfyAll(
			HaveField("Status", metav1.ConditionFalse),
			HaveField("Reason", "ChangeUnsupported"),
		))
	})

	It("keeps the storage class the volume was created with", func(ctx SpecContext) {
		class := createStorageClass(ctx, true)
		key := createGameServer(ctx, storageSpec(class))
		reconcileGameServer(ctx, key)

		patchGameServer(ctx, key, `{"spec":{"storage":{"storageClassName":"other"}}}`)
		reconcileGameServer(ctx, key)

		Expect(getStatefulSet(ctx, key).Spec.VolumeClaimTemplates[0].Spec.StorageClassName).To(HaveValue(Equal(class)))
		Expect(storageCondition(ctx, key)).To(SatisfyAll(
			HaveField("Status", metav1.ConditionFalse),
			HaveField("Reason", "ChangeUnsupported"),
		))
	})

	It("keeps the volume but still turns the server off when storage is disabled", func(ctx SpecContext) {
		key := createGameServer(ctx, storageSpec(createStorageClass(ctx, true)))
		reconcileGameServer(ctx, key)

		patchGameServer(ctx, key, `{"spec":{"replicas":0,"storage":{"enabled":false}}}`)
		reconcileGameServer(ctx, key)

		Expect(getStatefulSet(ctx, key).Spec.Replicas).To(HaveValue(Equal(int32(0))))
		Expect(claimTemplateSize(ctx, key)).To(Equal(initialSize), "a claim template cannot change")
		Expect(storageCondition(ctx, key)).To(SatisfyAll(
			HaveField("Status", metav1.ConditionFalse),
			HaveField("Reason", "ChangeUnsupported"),
		))
	})

	It("stays without storage but still turns the server off when storage is enabled", func(ctx SpecContext) {
		key := createGameServer(ctx, gamesv1alpha1.GameServerSpec{Storage: &gamesv1alpha1.StorageSpec{Enabled: new(false)}})
		reconcileGameServer(ctx, key)

		patchGameServer(ctx, key, `{"spec":{"replicas":0,"storage":{"enabled":true}}}`)
		reconcileGameServer(ctx, key)

		sts := getStatefulSet(ctx, key)
		Expect(sts.Spec.Replicas).To(HaveValue(Equal(int32(0))))
		Expect(sts.Spec.VolumeClaimTemplates).To(BeEmpty())
		Expect(sts.Spec.Template.Spec.Containers[0].VolumeMounts).To(BeEmpty())
		Expect(storageCondition(ctx, key)).To(SatisfyAll(
			HaveField("Status", metav1.ConditionFalse),
			HaveField("Reason", "ChangeUnsupported"),
		))
	})
})

func storageCondition(ctx context.Context, key types.NamespacedName) *metav1.Condition {
	GinkgoHelper()
	gs := &gamesv1alpha1.GameServer{}
	Expect(k8sClient.Get(ctx, key, gs)).To(Succeed())
	cond := meta.FindStatusCondition(gs.Status.Conditions, "StorageSynced")
	Expect(cond).NotTo(BeNil(), "GameServer has no StorageSynced condition")
	return cond
}

// createStorageClass creates a StorageClass that does or does not allow volume
// expansion, which the API server checks before it resizes a claim.
func createStorageClass(ctx context.Context, expandable bool) string {
	GinkgoHelper()
	sc := &storagev1.StorageClass{
		ObjectMeta:           metav1.ObjectMeta{GenerateName: "test-"},
		Provisioner:          "example.com/test",
		AllowVolumeExpansion: new(expandable),
	}
	Expect(k8sClient.Create(ctx, sc)).To(Succeed())
	DeferCleanup(func(ctx SpecContext) { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, sc))).To(Succeed()) })
	return sc.Name
}

// createClaim stands in for the bound claim that the StatefulSet controller and
// a provisioner, which envtest does not run, would make for the pod.
func createClaim(ctx context.Context, key types.NamespacedName, size, class string) {
	GinkgoHelper()
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: claimName(key), Namespace: key.Namespace},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: new(class),
			VolumeName:       "pv-" + key.Name,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
			},
		},
	}
	Expect(k8sClient.Create(ctx, pvc)).To(Succeed())
	DeferCleanup(func(ctx SpecContext) { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, pvc))).To(Succeed()) })

	pvc.Status.Phase = corev1.ClaimBound
	Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())
}

func claimSize(ctx context.Context, key types.NamespacedName) string {
	GinkgoHelper()
	pvc := &corev1.PersistentVolumeClaim{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: claimName(key), Namespace: key.Namespace}, pvc)).To(Succeed())
	return pvc.Spec.Resources.Requests.Storage().String()
}

func claimTemplateSize(ctx context.Context, key types.NamespacedName) string {
	GinkgoHelper()
	sts := getStatefulSet(ctx, key)
	Expect(sts.Spec.VolumeClaimTemplates).To(HaveLen(1))
	return sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests.Storage().String()
}

// claimName is the name the StatefulSet controller gives the pod's claim.
func claimName(key types.NamespacedName) string {
	return fmt.Sprintf("data-%s-0", key.Name)
}
