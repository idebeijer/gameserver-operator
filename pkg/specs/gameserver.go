package specs

import (
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"

	gamesv1alpha1 "github.com/idebeijer/gameserver-operator/api/v1alpha1"
	"github.com/idebeijer/gameserver-operator/pkg/utils"
)

// DataVolumeName names the StatefulSet's volume claim template and the volume
// mounted at /data. The StatefulSet controller names the pod's claim
// "data-<statefulset>-0".
const DataVolumeName = "data"

// VolumeClaimTemplate is the persistent storage a LinuxGSM StatefulSet claims for its pod.
type VolumeClaimTemplate struct {
	Size             resource.Quantity
	StorageClassName *string
}

// DesiredLinuxGSMVolumeClaimTemplate returns the storage gs asks for, or nil
// when gs disables storage.
func DesiredLinuxGSMVolumeClaimTemplate(gs *gamesv1alpha1.GameServer) *VolumeClaimTemplate {
	if gs.Spec.Storage != nil && gs.Spec.Storage.Enabled != nil && !*gs.Spec.Storage.Enabled {
		return nil
	}

	claim := &VolumeClaimTemplate{Size: resource.MustParse("10Gi")}
	if gs.Spec.Storage != nil {
		if gs.Spec.Storage.Size != "" {
			claim.Size = resource.MustParse(gs.Spec.Storage.Size)
		}
		claim.StorageClassName = gs.Spec.Storage.StorageClassName
	}
	return claim
}

// LinuxGSMVolumeClaimTemplateOf returns the data claim template sts carries, or
// nil when it has none.
func LinuxGSMVolumeClaimTemplateOf(sts *appsv1.StatefulSet) *VolumeClaimTemplate {
	for _, vct := range sts.Spec.VolumeClaimTemplates {
		if vct.Name == DataVolumeName {
			return &VolumeClaimTemplate{
				Size:             vct.Spec.Resources.Requests[v1.ResourceStorage],
				StorageClassName: vct.Spec.StorageClassName,
			}
		}
	}
	return nil
}

// BuildLinuxGSMGameServerStatefulSet builds the StatefulSet gs asks for.
func BuildLinuxGSMGameServerStatefulSet(gs *gamesv1alpha1.GameServer) *appsv1ac.StatefulSetApplyConfiguration {
	return BuildLinuxGSMGameServerStatefulSetWithClaim(gs, DesiredLinuxGSMVolumeClaimTemplate(gs))
}

// BuildLinuxGSMGameServerStatefulSetWithClaim builds the StatefulSet for gs with
// claim in place of the storage gs asks for, and without storage when claim is
// nil. Pass the template an existing StatefulSet has: the API server rejects
// any change to it.
func BuildLinuxGSMGameServerStatefulSetWithClaim(
	gs *gamesv1alpha1.GameServer, claim *VolumeClaimTemplate,
) *appsv1ac.StatefulSetApplyConfiguration {
	container := buildLinuxGSMContainer(gs, claim != nil)
	podSpec := buildLinuxGSMPodSpec(container)
	stsSpec := buildLinuxGSMStatefulSetSpec(gs, podSpec, claim)

	sts := appsv1ac.StatefulSet(gs.Name, gs.Namespace).
		WithLabels(map[string]string{}).
		WithAnnotations(map[string]string{}).
		WithSpec(stsSpec)

	return sts
}

func buildLinuxGSMContainer(gs *gamesv1alpha1.GameServer, storageEnabled bool) *corev1ac.ContainerApplyConfiguration {
	container := corev1ac.Container().
		WithName("gameserver").
		WithImage(fmt.Sprintf("gameservermanagers/gameserver:%s", gs.Spec.GameName)).
		WithImagePullPolicy(v1.PullIfNotPresent).
		WithSecurityContext(corev1ac.SecurityContext().
			WithAllowPrivilegeEscalation(false).
			WithCapabilities(corev1ac.Capabilities().
				WithDrop("ALL"),
			),
		).
		WithCommand("/app/entrypoint-user.sh").
		WithEnv(
			corev1ac.EnvVar().
				WithName("UPDATE_CHECK").
				WithValue("0"),
		)

	if gs.Spec.Resources != nil {
		resources := corev1ac.ResourceRequirements()
		if gs.Spec.Resources.Limits != nil {
			resources.WithLimits(gs.Spec.Resources.Limits)
		}
		if gs.Spec.Resources.Requests != nil {
			resources.WithRequests(gs.Spec.Resources.Requests)
		}
		container.WithResources(resources)
	}

	if gs.Spec.Service != nil {
		for _, port := range gs.Spec.Service.Ports {
			containerPort := port.Port
			if port.TargetPort.IntVal != 0 {
				containerPort = port.TargetPort.IntVal
			} else if port.TargetPort.StrVal != "" {
				continue
			}

			container.WithPorts(
				corev1ac.ContainerPort().
					WithName(port.Name).
					WithContainerPort(containerPort).
					WithProtocol(port.Protocol),
			)
		}
	}

	if storageEnabled {
		container.WithVolumeMounts(
			corev1ac.VolumeMount().
				WithName(DataVolumeName).
				WithMountPath("/data"),
		)
	}

	return container
}

func buildLinuxGSMPodSpec(container *corev1ac.ContainerApplyConfiguration) *corev1ac.PodSpecApplyConfiguration {
	return corev1ac.PodSpec().
		WithAutomountServiceAccountToken(false).
		WithSecurityContext(corev1ac.PodSecurityContext().
			WithRunAsNonRoot(true).
			WithRunAsUser(1000).
			WithRunAsGroup(1000).
			WithFSGroup(1000).
			WithFSGroupChangePolicy(v1.FSGroupChangeOnRootMismatch).
			WithSeccompProfile(corev1ac.SeccompProfile().
				WithType(v1.SeccompProfileTypeRuntimeDefault),
			),
		).
		WithContainers(container)
}

func buildLinuxGSMStatefulSetSpec(gs *gamesv1alpha1.GameServer,
	podSpec *corev1ac.PodSpecApplyConfiguration,
	claim *VolumeClaimTemplate,
) *appsv1ac.StatefulSetSpecApplyConfiguration {
	stsSpec := appsv1ac.StatefulSetSpec().
		WithReplicas(linuxGSMReplicas(gs)).
		WithSelector(metav1ac.LabelSelector().
			WithMatchLabels(gameServerLabels(gs)),
		).
		WithTemplate(
			corev1ac.PodTemplateSpec().
				WithLabels(gameServerLabels(gs)).
				WithSpec(podSpec),
		)

	if claim != nil {
		stsSpec.WithVolumeClaimTemplates(claim.applyConfiguration(gs.Namespace))
	}

	return stsSpec
}

// linuxGSMReplicas caps spec.replicas at 1 for objects stored before the CRD
// set that maximum: a GameServer runs one instance.
func linuxGSMReplicas(gs *gamesv1alpha1.GameServer) int32 {
	return min(gs.Spec.Replicas, 1)
}

func (c *VolumeClaimTemplate) applyConfiguration(namespace string) *corev1ac.PersistentVolumeClaimApplyConfiguration {
	pvcSpec := corev1ac.PersistentVolumeClaimSpec().
		WithAccessModes(v1.ReadWriteOnce).
		WithResources(corev1ac.VolumeResourceRequirements().
			WithRequests(v1.ResourceList{
				v1.ResourceStorage: c.Size,
			}),
		)

	if c.StorageClassName != nil {
		pvcSpec.WithStorageClassName(*c.StorageClassName)
	}

	return corev1ac.PersistentVolumeClaim(DataVolumeName, namespace).
		WithSpec(pvcSpec)
}

func gameServerLabels(gs *gamesv1alpha1.GameServer) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       utils.GameServerOperatorName,
		"app.kubernetes.io/instance":   gs.Name,
		"app.kubernetes.io/managed-by": utils.GameServerControllerName,
	}
}

func BuildGameServerService(gs *gamesv1alpha1.GameServer) *corev1ac.ServiceApplyConfiguration {
	if gs.Spec.Service == nil {
		return nil
	}

	servicePorts := make([]*corev1ac.ServicePortApplyConfiguration, 0, len(gs.Spec.Service.Ports))
	for _, port := range gs.Spec.Service.Ports {
		targetPort := port.TargetPort
		if targetPort.IntVal == 0 && targetPort.StrVal == "" {
			targetPort = intstr.FromInt32(port.Port)
		}

		servicePort := corev1ac.ServicePort().
			WithName(port.Name).
			WithProtocol(port.Protocol).
			WithPort(port.Port).
			WithTargetPort(targetPort)

		if port.NodePort != 0 {
			servicePort.WithNodePort(port.NodePort)
		}

		servicePorts = append(servicePorts, servicePort)
	}

	svc := corev1ac.Service(gs.Name, gs.Namespace).
		WithLabels(gameServerLabels(gs)).
		WithAnnotations(gs.Spec.Service.Annotations).
		WithSpec(corev1ac.ServiceSpec().
			WithType(gs.Spec.Service.Type).
			WithSelector(gameServerLabels(gs)).
			WithPorts(servicePorts...),
		)

	if gs.Spec.Service.ExternalTrafficPolicy != nil {
		svc.Spec.WithExternalTrafficPolicy(*gs.Spec.Service.ExternalTrafficPolicy)
	}

	if gs.Spec.Service.InternalTrafficPolicy != nil {
		svc.Spec.WithInternalTrafficPolicy(*gs.Spec.Service.InternalTrafficPolicy)
	}

	return svc
}
