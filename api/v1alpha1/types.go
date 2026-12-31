// Package v1alpha1 defines the workload identity API.
package v1alpha1

import (
	"fmt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var GroupVersion = schema.GroupVersion{Group: "matrix.platform.soap.coffee", Version: "v1alpha1"}

// Room is a managed membership and power-level entry, not an access allowlist.
type RoomRole string

const (
	RoleMember    RoomRole = "member"
	RoleModerator RoomRole = "moderator"
)

// PowerLevel translates the declared role to Matrix's numeric representation.
func (r RoomRole) PowerLevel() (int, error) {
	switch r {
	case RoleMember:
		return 0, nil
	case RoleModerator:
		return 50, nil
	default:
		return 0, fmt.Errorf("unsupported room role")
	}
}

type Room struct {
	ID   string   `json:"id"`
	Role RoomRole `json:"role"`
}
type MatrixIdentitySpec struct {
	DisplayName string `json:"displayName"`
	SecretName  string `json:"secretName"`
	Rooms       []Room `json:"rooms,omitempty"`
	// Increment to revoke current sessions and publish a new token.
	CredentialRevision int64 `json:"credentialRevision,omitempty"`
}
type MatrixIdentityStatus struct {
	UserID string `json:"userID,omitempty"`
	// Journal includes in-flight changes, so removal and deletion can resume.
	ManagedRooms []string           `json:"managedRooms,omitempty"`
	Conditions   []metav1.Condition `json:"conditions,omitempty"`
}
type MatrixIdentity struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              MatrixIdentitySpec   `json:"spec"`
	Status            MatrixIdentityStatus `json:"status,omitempty"`
}
type MatrixIdentityList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MatrixIdentity `json:"items"`
}

func (in *MatrixIdentity) DeepCopy() *MatrixIdentity {
	if in == nil {
		return nil
	}
	out := new(MatrixIdentity)
	*out = *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec.Rooms = append([]Room(nil), in.Spec.Rooms...)
	out.Status.ManagedRooms = append([]string(nil), in.Status.ManagedRooms...)
	out.Status.Conditions = append([]metav1.Condition(nil), in.Status.Conditions...)
	return out
}
func (in *MatrixIdentity) DeepCopyObject() runtime.Object { return in.DeepCopy() }
func (in *MatrixIdentityList) DeepCopyObject() runtime.Object {
	if in == nil {
		return nil
	}
	out := new(MatrixIdentityList)
	*out = *in
	out.ListMeta = *in.ListMeta.DeepCopy()
	out.Items = make([]MatrixIdentity, len(in.Items))
	for i := range in.Items {
		out.Items[i] = *in.Items[i].DeepCopy()
	}
	return out
}
func AddToScheme(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &MatrixIdentity{}, &MatrixIdentityList{}, &MatrixRoom{}, &MatrixRoomList{})
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}
