package remotetools

import (
	"context"
	"encoding/json"
	"testing"

	"zeta-assistant/internal/localdb"
)

// Некорректный JSON не может пройти внутри корректного JSON-RPC-запроса,
// поэтому проверяем эту границу напрямую, помимо тестов сессий SDK.
func TestResolveToolInputRejectsMalformedArgumentsBeforeHost(t *testing.T) {
	for _, name := range []string{"scenario_file_write.input.json", "scenarios_list.input.json"} {
		t.Run(name, func(t *testing.T) {
			_, schema := mustResolveInputSchema(name)
			for _, raw := range []string{"{", `{"host":`, "[]", "null", `"text"`, "true", "1"} {
				// БД со значением nil позволяет проверить, что неверный ввод не достигает выбора хоста.
				fields, host, inputError := resolveToolInput(context.Background(), nil, json.RawMessage(raw), schema)
				if fields != nil || host != (localdb.HostContext{}) || inputError == nil ||
					inputError.Code != "INVALID_ARGUMENT" || inputError.Message == "" {
					t.Fatalf("%q: fields=%v host=%+v error=%v", raw, fields, host, inputError)
				}
			}
		})
	}
}

func TestResolveToolInputKeepsOptionalArguments(t *testing.T) {
	t.Setenv("ZCODE_PLUGIN_DATA", t.TempDir())
	ctx := context.Background()
	db, err := localdb.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := addFixtureHost(ctx, db, "qa", "http://localhost:8080/__zeta/api"); err != nil {
		t.Fatal(err)
	}
	if _, err := localdb.UpdateSettings(ctx, db, localdb.SettingsUpdate{CurrentHostSet: true, CurrentHost: new("qa")}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"scenarios_list.input.json", "scenario_files_tree.input.json",
		"response_files_tree.input.json", "journal_list.input.json",
	} {
		t.Run(name, func(t *testing.T) {
			_, schema := mustResolveInputSchema(name)
			for _, raw := range []json.RawMessage{nil, {}, json.RawMessage("{}"), json.RawMessage(`{"host":"qa"}`)} {
				fields, host, inputError := resolveToolInput(ctx, db, raw, schema)
				if fields == nil || inputError != nil || host.Alias != "qa" {
					t.Fatalf("%q: fields=%v host=%+v error=%v", raw, fields, host, inputError)
				}
			}
			for _, raw := range []string{
				`{"host":null}`, `{"host":1}`, `{"host":false}`,
				`{"host":[]}`, `{"host":{}}`, `{"host":""}`,
				`{"host":"missing","extra":true}`,
			} {
				fields, host, inputError := resolveToolInput(ctx, nil, json.RawMessage(raw), schema)
				if fields != nil || host != (localdb.HostContext{}) || inputError == nil ||
					inputError.Code != "INVALID_ARGUMENT" || inputError.Message == "" {
					t.Fatalf("invalid input reached host resolution: %q: fields=%v host=%+v error=%v", raw, fields, host, inputError)
				}
			}
		})
	}
}

func TestResolveToolInputOmittedArgumentsStillRequireFields(t *testing.T) {
	for _, name := range []string{
		"file_read.input.json", "scenario_file_write.input.json", "response_file_write.input.json",
		"object_create.input.json", "object_rename.input.json", "object_delete.input.json",
		"scenario_activate.input.json", "journal_get.input.json", "journal_clear.input.json",
	} {
		t.Run(name, func(t *testing.T) {
			_, schema := mustResolveInputSchema(name)
			for _, raw := range []json.RawMessage{nil, {}, json.RawMessage("{}")} {
				fields, host, inputError := resolveToolInput(context.Background(), nil, raw, schema)
				if fields != nil || host != (localdb.HostContext{}) || inputError == nil ||
					inputError.Code != "INVALID_ARGUMENT" || inputError.Message == "" {
					t.Fatalf("missing required arguments reached host resolution: %q: fields=%v host=%+v error=%v", raw, fields, host, inputError)
				}
			}
		})
	}
}
