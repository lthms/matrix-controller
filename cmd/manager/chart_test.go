package main

import (
	"bytes"
	"io"
	"os/exec"
	"testing"

	rbac "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func TestChartNamespaces(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is needed for chart permission checks")
	}
	for _, scoped := range []bool{false, true} {
		args := []string{"template", "controller", "../../charts/matrix-controller", "--namespace", "controller-system", "--set", "image=test,serverName=test,publicURL=https://test,homeserverURL=http://test"}
		allowed := map[string]bool{"controller-system": true}
		if scoped {
			args = append(args, "--set", "watchNamespaces={team-a,team-b}")
			allowed = map[string]bool{"team-a": true, "team-b": true}
		}
		output, err := exec.Command("helm", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("helm: %v: %s", err, output)
		}
		decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(output), 4096)
		roleCount := 0
		for {
			var object struct {
				metav1.TypeMeta `json:",inline"`
				Metadata        metav1.ObjectMeta `json:"metadata"`
				Rules           []rbac.PolicyRule `json:"rules"`
				Subjects        []rbac.Subject    `json:"subjects"`
			}
			err = decoder.Decode(&object)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if object.Kind == "ClusterRole" || object.Kind == "ClusterRoleBinding" {
				t.Fatal("chart granted cluster-wide permissions")
			}
			if object.Kind != "Role" && object.Kind != "RoleBinding" {
				continue
			}
			ns := object.Metadata.Namespace
			if ns == "" {
				ns = "controller-system"
			}
			leader := object.Metadata.Name == "matrix-identity-controller-leader"
			if leader && ns != "controller-system" {
				t.Fatal("leader election escaped controller namespace")
			}
			if !leader && !allowed[ns] {
				t.Fatalf("unexpected workload permission in %s", ns)
			}
			for _, subject := range object.Subjects {
				if subject.Namespace != "controller-system" || subject.Name != "matrix-identity-controller" {
					t.Fatal("unexpected RBAC subject")
				}
			}
			if object.Kind == "Role" && !leader {
				roleCount++
			}
			for _, rule := range object.Rules {
				for _, resource := range rule.Resources {
					if resource == "secrets" {
						for _, verb := range rule.Verbs {
							if verb == "list" || verb == "watch" || verb == "*" {
								t.Fatal("bulk Secret read permitted")
							}
						}
					}
					if leader && resource != "leases" {
						t.Fatal("leader role grants workload access")
					}
				}
			}
		}
		if roleCount != len(allowed) {
			t.Fatalf("got %d workload roles, want %d", roleCount, len(allowed))
		}
	}
}
