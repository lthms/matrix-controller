package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// RoomMember selects either a local MatrixIdentity or a human email address.
type RoomMember struct {
	IdentityRef string   `json:"identityRef,omitempty"`
	Email       string   `json:"email,omitempty"`
	Role        RoomRole `json:"role"`
}
type MatrixRoomSpec struct {
	Visibility  string       `json:"visibility,omitempty"`
	Closed      bool         `json:"closed,omitempty"`
	DisplayName string       `json:"displayName"`
	Topic       string       `json:"topic,omitempty"`
	Members     []RoomMember `json:"members,omitempty"`
}
type HumanBinding struct {
	Email  string `json:"email"`
	UserID string `json:"userID"`
}

type MatrixRoomStatus struct {
	DeletionRoomID string             `json:"deletionRoomID,omitempty"`
	ManagedHumans  []HumanBinding     `json:"managedHumans,omitempty"`
	RoomID         string             `json:"roomID,omitempty"`
	RoomAlias      string             `json:"roomAlias,omitempty"`
	Conditions     []metav1.Condition `json:"conditions,omitempty"`
}
type MatrixRoom struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              MatrixRoomSpec   `json:"spec"`
	Status            MatrixRoomStatus `json:"status,omitempty"`
}
type MatrixRoomList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MatrixRoom `json:"items"`
}

func (in *MatrixRoom) DeepCopy() *MatrixRoom {
	if in == nil {
		return nil
	}
	out := new(MatrixRoom)
	*out = *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec.Members = append([]RoomMember(nil), in.Spec.Members...)
	out.Status.ManagedHumans = append([]HumanBinding(nil), in.Status.ManagedHumans...)
	out.Status.Conditions = append([]metav1.Condition(nil), in.Status.Conditions...)
	return out
}
func (in *MatrixRoom) DeepCopyObject() runtime.Object { return in.DeepCopy() }
func (in *MatrixRoomList) DeepCopyObject() runtime.Object {
	if in == nil {
		return nil
	}
	out := new(MatrixRoomList)
	*out = *in
	out.ListMeta = *in.ListMeta.DeepCopy()
	out.Items = make([]MatrixRoom, len(in.Items))
	for i := range in.Items {
		out.Items[i] = *in.Items[i].DeepCopy()
	}
	return out
}
