// wire_tasks.go — the composition root of the Tasks module (BRD §6.8).

package host

import (
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"
	tasksservice "github.com/leadkart/leadkart-go/internal/tasks/service"
)

// ----- Tasks wiring ----------------------------------------------------------

// WireTasks wires the Tasks module per BRD §6.8 (Phase C.2). Shares
// the pool + transactor with Identity / Platform / CRM. MembershipReader
// binds to the identity-side composition-root adapter declared in
// wire_host.go; the work-item scope reads the shared reporting-tree reader.
func WireTasks(deps Deps) tasksapp.Application {
	tree := NewProductionHierarchyReader(deps.Tx)
	return tasksservice.NewApplication(deps.Pool, deps.Tx, tasksservice.Neighbours{Members: bridges.NewTaskMembers(tree), Team: tree}, deps.Now)
}
