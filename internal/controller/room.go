package controller

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const RoomFinalizer = "matrix.platform.soap.coffee/delete-room"

type RoomMatrix interface {
	ResolveEmail(context.Context, string) (string, error)
	InviteHuman(context.Context, string, string, int) error
	RemoveHuman(context.Context, string, string) error
	VerifyRoomDeletion(context.Context, string, string, string) (string, error)
	DeleteRoom(context.Context, string) (bool, error)
	EnsureManagedRoom(context.Context, string, string, string, string, string, string, bool) (string, string, error)
}
type RoomReconciler struct {
	MutationLock *sync.Mutex
	client.Client
	Matrix RoomMatrix
}

func (r *RoomReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	// Both controllers update shared Matrix power-level events.
	if r.MutationLock != nil {
		r.MutationLock.Lock()
		defer r.MutationLock.Unlock()
	}
	obj := new(api.MatrixRoom)
	if err := r.Get(ctx, req.NamespacedName, obj); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !obj.DeletionTimestamp.IsZero() {
		return r.remove(ctx, obj)
	}
	if !controllerutil.ContainsFinalizer(obj, RoomFinalizer) {
		controllerutil.AddFinalizer(obj, RoomFinalizer)
		return ctrl.Result{RequeueAfter: time.Second}, r.Update(ctx, obj)
	}
	before := obj.DeepCopy()
	roomID, alias, err := r.Matrix.EnsureManagedRoom(ctx, string(obj.UID), obj.Name, obj.Status.RoomID, obj.Spec.DisplayName, obj.Spec.Topic, obj.Spec.Visibility, obj.Spec.Closed)
	if err == nil {
		obj.Status.RoomID, obj.Status.RoomAlias = roomID, alias
		err = r.syncHumans(ctx, obj)
	}
	if err == nil {
		for _, member := range obj.Spec.Members {
			if member.IdentityRef == "" {
				continue
			}
			identity := new(api.MatrixIdentity)
			if e := r.Get(ctx, types.NamespacedName{Namespace: obj.Namespace, Name: member.IdentityRef}, identity); e != nil || !identity.DeletionTimestamp.IsZero() {
				err = fmt.Errorf("referenced MatrixIdentity %q is unavailable in this namespace", member.IdentityRef)
				break
			}
		}
	}
	status, reason, message := metav1.ConditionTrue, "Reconciled", "Room settings, human invitations, and identity references are ready; check identities for workload membership readiness"
	if err != nil {
		status, reason, message = metav1.ConditionFalse, "ReconcileFailed", err.Error()
	}
	meta.SetStatusCondition(&obj.Status.Conditions, metav1.Condition{Type: "Ready", Status: status, Reason: reason, Message: message, ObservedGeneration: obj.Generation})
	if !reflect.DeepEqual(before.Status, obj.Status) {
		if e := r.Status().Patch(ctx, obj, client.MergeFrom(before)); e != nil {
			return ctrl.Result{}, e
		}
	}
	return ctrl.Result{RequeueAfter: time.Minute}, err
}

// A room change can remove members as well as add them. Enqueue all identities
// in its namespace so removed references and deletion also reconcile promptly.
func (r *Reconciler) RoomChanged(ctx context.Context, obj client.Object) []ctrl.Request {
	list := new(api.MatrixIdentityList)
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "cannot enqueue identities; periodic reconciliation will retry")
		return nil
	}
	requests := make([]ctrl.Request, 0, len(list.Items))
	for _, identity := range list.Items {
		requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&identity)})
	}
	return requests
}
func (r *RoomReconciler) IdentityChanged(ctx context.Context, obj client.Object) []ctrl.Request {
	list := new(api.MatrixRoomList)
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "cannot enqueue rooms; periodic reconciliation will retry")
		return nil
	}
	var requests []ctrl.Request
	for _, room := range list.Items {
		for _, member := range room.Spec.Members {
			if member.IdentityRef == obj.GetName() {
				requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&room)})
				break
			}
		}
	}
	return requests
}

// Journal resolved user IDs before any invitation or role change. This allows
// removed entries and failed requests to be cleaned up without email lookup.
func (r *RoomReconciler) syncHumans(ctx context.Context, obj *api.MatrixRoom) error {
	levels := map[string]int{}
	emails := map[string]bool{}
	var desired []api.HumanBinding
	for _, member := range obj.Spec.Members {
		if member.Email == "" {
			continue
		}
		email := strings.ToLower(member.Email)
		if emails[email] {
			return fmt.Errorf("duplicate email member")
		}
		emails[email] = true
		level, err := member.Role.PowerLevel()
		if err != nil {
			return err
		}
		user, err := r.Matrix.ResolveEmail(ctx, email)
		if err != nil {
			return err
		}
		if _, ok := levels[user]; ok {
			return fmt.Errorf("multiple email entries resolve to the same Matrix account")
		}
		levels[user] = level
		desired = append(desired, api.HumanBinding{Email: email, UserID: user})
	}
	for _, binding := range desired {
		if !slices.ContainsFunc(obj.Status.ManagedHumans, func(old api.HumanBinding) bool { return old.UserID == binding.UserID }) {
			obj.Status.ManagedHumans = append(obj.Status.ManagedHumans, binding)
		}
	}
	if err := r.Status().Update(ctx, obj); err != nil {
		return fmt.Errorf("cannot save human membership journal")
	}
	for _, binding := range obj.Status.ManagedHumans {
		if _, keep := levels[binding.UserID]; !keep {
			if err := r.Matrix.RemoveHuman(ctx, binding.UserID, obj.Status.RoomID); err != nil {
				return err
			}
		}
	}
	for _, binding := range desired {
		if err := r.Matrix.InviteHuman(ctx, binding.UserID, obj.Status.RoomID, levels[binding.UserID]); err != nil {
			return err
		}
	}
	obj.Status.ManagedHumans = desired
	return nil
}
func (r *RoomReconciler) remove(ctx context.Context, obj *api.MatrixRoom) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(obj, RoomFinalizer) {
		return ctrl.Result{}, nil
	}
	if obj.Status.DeletionRoomID == "" {
		roomID, err := r.Matrix.VerifyRoomDeletion(ctx, string(obj.UID), obj.Name, obj.Status.RoomID)
		if err != nil {
			return ctrl.Result{}, err
		}
		if roomID != "" {
			obj.Status.RoomID, obj.Status.DeletionRoomID = roomID, roomID
			if err := r.Status().Update(ctx, obj); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	} else {
		// Allow identities to remove journaled memberships before purging the room.
		identities := new(api.MatrixIdentityList)
		if err := r.List(ctx, identities, client.InNamespace(obj.Namespace)); err != nil {
			return ctrl.Result{}, err
		}
		for _, identity := range identities.Items {
			if slices.Contains(identity.Status.ManagedRooms, obj.Status.DeletionRoomID) {
				return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
			}
		}
		done, err := r.Matrix.DeleteRoom(ctx, obj.Status.DeletionRoomID)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !done {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
	}
	controllerutil.RemoveFinalizer(obj, RoomFinalizer)
	return ctrl.Result{}, r.Update(ctx, obj)
}
