package main

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/sys"
	"modernc.org/sqlite"
)

func require(ok bool, message string) {
	if !ok {
		panic(message)
	}
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func storage(path string) {
	db, err := sql.Open("sqlite", path)
	check(err)
	defer db.Close()
	db.SetMaxOpenConns(2)
	var mode, version string
	check(db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode))
	require(mode == "wal", "WAL unavailable")
	check(db.QueryRow("SELECT sqlite_version()").Scan(&version))
	_, err = db.Exec("CREATE TABLE checkpoint (n INTEGER); INSERT INTO checkpoint VALUES (64)")
	check(err)
	tx, err := db.Begin()
	check(err)
	defer tx.Rollback()
	_, err = tx.Exec("UPDATE checkpoint SET n = 96")
	check(err)
	var offset int
	check(db.QueryRow("SELECT n FROM checkpoint").Scan(&offset))
	require(offset == 64, "uncommitted update visible")
	_, err = db.Exec("UPDATE checkpoint SET n = 128")
	var busy *sqlite.Error
	require(errors.As(err, &busy) && busy.Code() == 5, "expected SQLITE_BUSY")
	check(tx.Rollback())
	check(db.Close())
	reopened, err := sql.Open("sqlite", path)
	check(err)
	defer reopened.Close()
	check(reopened.QueryRow("SELECT n FROM checkpoint").Scan(&offset))
	require(offset == 64, "rollback or persistence failure")
	fmt.Println("SQLite", version, "WAL, contention, rollback and reopen passed")
}

func module(body string) []byte {
	data, err := hex.DecodeString("0061736d01000000" + body)
	check(err)
	return data
}

func sandbox() {
	ctx := context.Background()
	config := wazero.NewRuntimeConfig().WithMemoryLimitPages(1).WithCloseOnContextDone(true)
	r := wazero.NewRuntimeWithConfig(ctx, config)
	defer r.Close(ctx)
	const run = "030201000707010372756e0000"
	m, err := r.Instantiate(ctx, module("0105016000017f"+run+"0a06010400412a0b"))
	check(err)
	answer, err := m.ExportedFunction("run").Call(ctx)
	check(err)
	require(len(answer) == 1 && answer[0] == 42, "wrong return value")

	void := "010401600000"
	unknown, err := r.CompileModule(ctx, module(void+"020d0104686f7374046f70656e0000"))
	check(err)
	_, err = r.InstantiateModule(ctx, unknown, wazero.NewModuleConfig())
	require(err != nil, "unprovided import resolved")
	_, err = r.CompileModule(ctx, module("0503010001"))
	check(err)
	_, err = r.CompileModule(ctx, module("0503010002"))
	require(err != nil, "memory limit failed")

	loop, err := r.Instantiate(ctx, module(void+run+"0a0901070003400c000b0b"))
	check(err)
	deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err = loop.ExportedFunction("run").Call(deadline)
	var exit *sys.ExitError
	require(errors.As(err, &exit) && exit.ExitCode() == sys.ExitCodeDeadlineExceeded &&
		loop.IsClosed(), "running guest did not terminate at deadline")
	fmt.Println("wazero return, import rejection, memory cap and timeout passed")
}

func main() {
	dir, err := os.MkdirTemp("", "m0-")
	check(err)
	defer os.RemoveAll(dir)
	storage(filepath.Join(dir, "probe.db"))
	sandbox()
}
