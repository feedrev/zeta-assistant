package main

import (
	"context"
	"errors"
	"fmt"
	"log"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/localdb"
	"zeta-assistant/internal/localtools"
	"zeta-assistant/internal/remotetools"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() (err error) {
	db, err := localdb.Open(context.Background())
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close database: %w", closeErr))
		}
	}()

	httpClient := api.NewClient()
	defer httpClient.Close()

	server := mcp.NewServer(
		&mcp.Implementation{
			Name:    "zeta-assistant",
			Version: "0.1.0",
		},
		nil,
	)

	localtools.RegisterPing(server)

	localtools.RegisterProjects(server, db)
	localtools.RegisterHosts(server, db)
	localtools.RegisterHostUpdateURL(server, db)
	localtools.RegisterHostRemove(server, db)
	localtools.RegisterSettings(server, db)
	localtools.RegisterIndexFind(server, db)
	localtools.RegisterIndexPut(server, db)
	localtools.RegisterIndexRemove(server, db)
	localtools.RegisterKnowledgeFind(server, db)
	localtools.RegisterKnowledgePut(server, db)
	localtools.RegisterKnowledgeRemove(server, db)
	remotetools.RegisterScenarios(server, db, httpClient)
	remotetools.RegisterScenarioActivate(server, db, httpClient)
	remotetools.RegisterScenarioStop(server, db, httpClient)
	remotetools.RegisterJournalClear(server, db, httpClient)
	remotetools.RegisterJournalList(server, db, httpClient)
	remotetools.RegisterJournalGet(server, db, httpClient)
	remotetools.RegisterScenarioFilesTree(server, db, httpClient)
	remotetools.RegisterResponseFilesTree(server, db, httpClient)
	remotetools.RegisterFileRead(server, db, httpClient)
	remotetools.RegisterResponseFileWrite(server, db, httpClient)
	remotetools.RegisterScenarioFileWrite(server, db, httpClient)
	remotetools.RegisterObjectCreate(server, db, httpClient)
	remotetools.RegisterObjectRename(server, db, httpClient)
	remotetools.RegisterObjectDelete(server, db, httpClient)

	return server.Run(context.Background(), StdioTransport())
}
