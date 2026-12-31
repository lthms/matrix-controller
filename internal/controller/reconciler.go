package controller

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	api "github.com/lthms/matrix-controller/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const Finalizer = "matrix.platform.soap.coffee/revoke-access"
const revisionKey = "matrix.platform.soap.coffee/credential-revision"

type Matrix interface {
	EnsureAccount(context.Context, string, string) error
	TokenValid(context.Context, string, string) (bool, error)
	Revoke(context.Context, string) error
	Issue(context.Context, string) (string, error)
	SetRoom(context.Context, string, string, int) error
	RemoveRoom(context.Context, string, string) error
}
type Reconciler struct {
	MutationLock *sync.Mutex
	client.Client
	Matrix                Matrix
	ServerName, PublicURL string
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	// Both controllers update shared Matrix power-level events.
	if r.MutationLock != nil {
		r.MutationLock.Lock()
		defer r.MutationLock.Unlock()
	}
	obj := new(api.MatrixIdentity)
	if e := r.Get(ctx, req.NamespacedName, obj); e != nil {
		return ctrl.Result{}, client.IgnoreNotFound(e)
	}
	if !obj.DeletionTimestamp.IsZero() {
		return r.remove(ctx, obj)
	}
	if !controllerutil.ContainsFinalizer(obj, Finalizer) {
		controllerutil.AddFinalizer(obj, Finalizer)
		return ctrl.Result{RequeueAfter: time.Second}, r.Update(ctx, obj)
	}
	err := r.sync(ctx, obj)
	status := metav1.ConditionTrue
	reason := "Reconciled"
	message := "Account, token Secret, and managed rooms are ready"
	if err != nil {
		status = metav1.ConditionFalse
		reason = "ReconcileFailed"
		message = err.Error()
	}
	before := obj.DeepCopy()
	meta.SetStatusCondition(&obj.Status.Conditions, metav1.Condition{Type: "Ready", Status: status, Reason: reason, Message: message, ObservedGeneration: obj.Generation})
	if e := r.Status().Patch(ctx, obj, client.MergeFrom(before)); e != nil {
		return ctrl.Result{}, e
	}
	return ctrl.Result{RequeueAfter: time.Minute}, err
}
func (r *Reconciler) ownedSecret(ctx context.Context, obj *api.MatrixIdentity) (*corev1.Secret, error) {
	secret := new(corev1.Secret)
	e := r.Get(ctx, types.NamespacedName{Namespace: obj.Namespace, Name: obj.Spec.SecretName}, secret)
	if apierrors.IsNotFound(e) {
		return nil, nil
	}
	if e != nil {
		return nil, fmt.Errorf("cannot read output Secret")
	}
	owner := metav1.GetControllerOf(secret)
	if owner == nil || owner.UID != obj.UID || owner.Kind != "MatrixIdentity" || owner.APIVersion != api.GroupVersion.String() {
		return nil, fmt.Errorf("output Secret belongs to another owner")
	}
	return secret, nil
}
func (r *Reconciler) saveStatus(ctx context.Context, obj *api.MatrixIdentity) error {
	if e := r.Status().Update(ctx, obj); e != nil {
		return fmt.Errorf("cannot save identity status")
	}
	return nil
}
func (r *Reconciler) sync(ctx context.Context, obj *api.MatrixIdentity) error {
	secret, e := r.ownedSecret(ctx, obj)
	if e != nil {
		return e
	}
	user := "@workload_" + string(obj.UID) + ":" + r.ServerName
	if obj.UID == "" {
		return fmt.Errorf("identity has no Kubernetes UID")
	}
	if obj.Status.UserID != "" && obj.Status.UserID != user {
		return fmt.Errorf("identity server or user ID changed; restore the original settings")
	}
	desired, e := r.desiredRooms(ctx, obj)
	if e != nil {
		return e
	}
	roomIDs := make([]string, 0, len(desired))
	for room := range desired {
		roomIDs = append(roomIDs, room)
	}
	slices.Sort(roomIDs)
	if e = r.Matrix.EnsureAccount(ctx, user, obj.Spec.DisplayName); e != nil {
		return e
	}
	obj.Status.UserID = user
	// Persist the union before changing rooms so removal can resume after a crash.
	for _, room := range roomIDs {
		if !slices.Contains(obj.Status.ManagedRooms, room) {
			obj.Status.ManagedRooms = append(obj.Status.ManagedRooms, room)
		}
	}
	if e = r.saveStatus(ctx, obj); e != nil {
		return e
	}
	for _, room := range obj.Status.ManagedRooms {
		if _, ok := desired[room]; !ok {
			if e = r.Matrix.RemoveRoom(ctx, user, room); e != nil {
				return e
			}
		}
	}
	for _, room := range roomIDs {
		if e = r.Matrix.SetRoom(ctx, user, room, desired[room]); e != nil {
			return e
		}
	}
	obj.Status.ManagedRooms = roomIDs
	if e = r.saveStatus(ctx, obj); e != nil {
		return e
	}
	revision := strconv.FormatInt(obj.Spec.CredentialRevision, 10)
	valid := false
	if secret != nil && secret.Annotations[revisionKey] == revision && string(secret.Data["USER_ID"]) == user && len(secret.Data["ACCESS_TOKEN"]) > 0 {
		valid, e = r.Matrix.TokenValid(ctx, user, string(secret.Data["ACCESS_TOKEN"]))
		if e != nil {
			return e
		}
	}
	if valid {
		if string(secret.Data["HOMESERVER_URL"]) != r.PublicURL {
			secret.Data["HOMESERVER_URL"] = []byte(r.PublicURL)
			if e = r.Update(ctx, secret); e != nil {
				return fmt.Errorf("cannot update output Secret URL")
			}
		}
		return nil
	}
	// Revoke first, including tokens orphaned by a previous failed Secret write.
	if e = r.Matrix.Revoke(ctx, user); e != nil {
		return e
	}
	token, e := r.Matrix.Issue(ctx, user)
	if e != nil {
		return e
	}
	if secret == nil {
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: obj.Spec.SecretName, Namespace: obj.Namespace}}
	}
	secret.Type = corev1.SecretTypeOpaque
	secret.Data = map[string][]byte{"HOMESERVER_URL": []byte(r.PublicURL), "USER_ID": []byte(user), "ACCESS_TOKEN": []byte(token)}
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations[revisionKey] = revision
	if e = controllerutil.SetControllerReference(obj, secret, r.Scheme()); e != nil {
		return fmt.Errorf("cannot set output Secret owner")
	}
	if secret.ResourceVersion == "" {
		e = r.Create(ctx, secret)
	} else {
		e = r.Update(ctx, secret)
	}
	if e != nil {
		_ = r.Matrix.Revoke(ctx, user)
		return fmt.Errorf("cannot write output Secret; session publication will retry")
	}
	return nil
}
func (r *Reconciler) remove(ctx context.Context, obj *api.MatrixIdentity) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(obj, Finalizer) {
		return ctrl.Result{}, nil
	}
	if obj.Status.UserID != "" {
		if obj.Status.UserID != "@workload_"+string(obj.UID)+":"+r.ServerName {
			return ctrl.Result{}, fmt.Errorf("identity server or user ID changed; restore the original settings")
		}
		if e := r.Matrix.Revoke(ctx, obj.Status.UserID); e != nil {
			return ctrl.Result{}, e
		}
		for _, room := range obj.Status.ManagedRooms {
			if e := r.Matrix.RemoveRoom(ctx, obj.Status.UserID, room); e != nil {
				return ctrl.Result{}, e
			}
		}
	}
	secret, e := r.ownedSecret(ctx, obj)
	if e != nil {
		return ctrl.Result{}, e
	}
	if secret != nil {
		if e = r.Delete(ctx, secret, client.Preconditions{UID: &secret.UID}); e != nil && !apierrors.IsNotFound(e) {
			return ctrl.Result{}, fmt.Errorf("cannot delete output Secret")
		}
	}
	controllerutil.RemoveFinalizer(obj, Finalizer)
	return ctrl.Result{}, r.Update(ctx, obj)
}

// Identities own all membership changes, whether declared here or in a room.
// This keeps token revocation and membership cleanup under one reconciler.
func (r *Reconciler) desiredRooms(ctx context.Context, obj *api.MatrixIdentity) (map[string]int, error) {
	rooms := new(api.MatrixRoomList)
	if err := r.List(ctx, rooms, client.InNamespace(obj.Namespace)); err != nil {
		return nil, fmt.Errorf("cannot list MatrixRoom resources")
	}
	managed := map[string]bool{}
	desired := map[string]int{}
	for _, room := range rooms.Items {
		if room.Status.RoomID != "" {
			managed[room.Status.RoomID] = true
		}
		if !room.DeletionTimestamp.IsZero() {
			continue
		}
		for _, member := range room.Spec.Members {
			if member.IdentityRef != obj.Name {
				continue
			}
			if room.Status.RoomID == "" {
				return nil, fmt.Errorf("MatrixRoom %q has no room ID yet", room.Name)
			}
			level, err := member.Role.PowerLevel()
			if err != nil {
				return nil, err
			}
			desired[room.Status.RoomID] = level
		}
	}
	for _, room := range obj.Spec.Rooms {
		if managed[room.ID] {
			return nil, fmt.Errorf("declare membership in MatrixRoom.members for controller-created rooms")
		}
		level, err := room.Role.PowerLevel()
		if err != nil {
			return nil, err
		}
		desired[room.ID] = level
	}
	return desired, nil
}
