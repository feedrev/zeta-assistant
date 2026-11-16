package main

import (
	"context"
	"log"

	"zeta-assistant/internal/api"
	"zeta-assistant/internal/config"
	"zeta-assistant/internal/localtools"
	"zeta-assistant/internal/remotetools"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	store, err := config.Open(context.Background())
	if err != nil {
		return err
	}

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

	localtools.RegisterProjects(server, store)
	localtools.RegisterHosts(server, store)
	localtools.RegisterHostUpdateURL(server, store)
	localtools.RegisterHostRemove(server, store)
	localtools.RegisterSettings(server, store)
	remotetools.RegisterScenarios(server, store, httpClient)
	remotetools.RegisterScenarioActivate(server, store, httpClient)
	remotetools.RegisterScenarioStop(server, store, httpClient)
	remotetools.RegisterJournalClear(server, store, httpClient)
	remotetools.RegisterJournalList(server, store, httpClient)
	remotetools.RegisterJournalGet(server, store, httpClient)
	remotetools.RegisterScenarioFilesTree(server, store, httpClient)
	remotetools.RegisterResponseFilesTree(server, store, httpClient)
	remotetools.RegisterFileRead(server, store, httpClient)
	remotetools.RegisterResponseFileWrite(server, store, httpClient)
	remotetools.RegisterScenarioFileWrite(server, store, httpClient)
	remotetools.RegisterObjectCreate(server, store, httpClient)
	remotetools.RegisterObjectRename(server, store, httpClient)
	remotetools.RegisterObjectDelete(server, store, httpClient)

	return server.Run(context.Background(), StdioTransport())
}
