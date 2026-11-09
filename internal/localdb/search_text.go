package localdb

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"sync"

	"modernc.org/sqlite"
)

var registerSearchLower = sync.OnceValue(func() error {
	return sqlite.RegisterFunction("zeta_search_lower", &sqlite.FunctionImpl{
		NArgs:         1,
		Deterministic: true,
		// В этой версии драйвера VolatileArgs сохраняет NUL в TEXT.
		VolatileArgs: true,
		Scalar: func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			if args[0] == nil {
				return nil, nil
			}
			text, ok := args[0].(string)
			if !ok {
				return nil, fmt.Errorf("zeta_search_lower expects text or NULL, got %T", args[0])
			}
			// Аргумент ссылается на временную память SQLite; результат должен владеть своими байтами.
			return strings.Clone(strings.ToLower(text)), nil
		},
	})
})
