package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// NewEmployeeDocuments wires the members' documents over files.
func NewEmployeeDocuments(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, files app.EmployeeFiles) app.EmployeeDocuments {
	documents := adapters.NewEmployeeDocumentRepository(tx)
	reach := command.NewAuthorityReads(adapters.NewMembershipRepository(pool, tx), adapters.NewRoleRepository(pool, tx), adapters.NewPersonRepository(pool, tx))
	return app.EmployeeDocuments{
		Commands: command.NewEmployeeDocumentCommands(documents, reach, files, now),
		Queries:  query.NewEmployeeDocumentQueries(documents, reach, adapters.NewMemberNamesPG(pool, tx), files, now),
	}
}
