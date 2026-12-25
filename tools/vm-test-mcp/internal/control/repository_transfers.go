package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/state"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

func (d *repository) CreateTransfer(ctx context.Context, doc *Transfer, objects map[string]state.TransferObject) error {
	return d.transaction(ctx, nil, func(ctx context.Context, tx *sql.Tx) error {
		if err := doc.store(ctx, tx); err != nil {
			return err
		}
		for name, object := range objects {
			body, err := json.Marshal(object)
			if err != nil {
				return err
			}
			if err = putTransferObject(ctx, tx, doc.ID, name, body); err != nil {
				return err
			}
		}
		return nil
	})
}

// StoreTransferObject records one object without rewriting the cache inventory.
// Its file must already be durable and immutable. The index commit publishes it;
// failure leaves the prior index and file intact.
func (d *repository) StoreTransferObject(ctx context.Context, id, name string, object state.TransferObject) error {
	body, err := json.Marshal(object)
	if err != nil {
		return err
	}
	return d.transaction(ctx, nil, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO input_objects(sha256,size,body,updated) VALUES(?,?,?,?)
 ON CONFLICT(sha256) DO UPDATE SET updated=excluded.updated WHERE input_objects.size=excluded.size`,
			object.SHA256, object.Size, body, time.Now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return wire.Fail("integrity_mismatch", "Input digest has a different verified size")
		}
		result, err = tx.ExecContext(ctx, `UPDATE transfer_objects SET body=? WHERE transfer_id=? AND name=? AND body IS NULL AND expected_size=? AND expected_sha256=?`, body, id, name, object.Size, object.SHA256)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 1 {
			return err
		}
		var retained []byte
		if err = tx.QueryRowContext(ctx, "SELECT body FROM transfer_objects WHERE transfer_id=? AND name=?", id, name).Scan(&retained); err != nil {
			return err
		}
		if string(retained) != string(body) {
			return wire.Fail("object_conflict", "Upload object does not match its immutable publication")
		}
		return nil
	})
}

func putTransferObject(ctx context.Context, tx *sql.Tx, id, name string, body []byte) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO transfer_objects(transfer_id,name,expected_size,expected_sha256,body) VALUES(?,?,json_extract(?,'$.size'),json_extract(?,'$.sha256'),?)`, id, name, body, body, body)
	return err
}

func (d *repository) TransferObjects(ctx context.Context, id string) (map[string]state.TransferObject, int64, error) {
	return d.readObjects(ctx, "SELECT name,body FROM transfer_objects WHERE transfer_id=? AND body IS NOT NULL ORDER BY name", id)
}

func (d *repository) readObjects(ctx context.Context, query, id string) (map[string]state.TransferObject, int64, error) {
	rows, err := d.QueryContext(ctx, query, id)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	objects := map[string]state.TransferObject{}
	var total int64
	for rows.Next() {
		var name string
		var body []byte
		var value state.TransferObject
		if err = rows.Scan(&name, &body); err != nil {
			return nil, 0, err
		}
		if err = json.Unmarshal(body, &value); err != nil {
			return nil, 0, fmt.Errorf("invalid transfer object metadata: %w", err)
		}
		if value.Size < 0 || value.Size > math.MaxInt64-total {
			return nil, 0, fmt.Errorf("invalid transfer object size")
		}
		objects[name] = value
		total += value.Size
	}
	return objects, total, rows.Err()
}

func (d *repository) DeclareUpload(ctx context.Context, doc *Transfer, items []wire.UploadObject) error {
	return d.transaction(ctx, []record{doc}, func(ctx context.Context, tx *sql.Tx) error {
		declare, err := tx.PrepareContext(ctx, `INSERT INTO transfer_objects(transfer_id,name,expected_size,expected_sha256) VALUES(?,?,?,?)`)
		if err != nil {
			return err
		}
		defer declare.Close()
		for _, o := range items {
			if _, err = declare.ExecContext(ctx, doc.ID, o.Name, o.Size, o.SHA256); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *repository) reusableObjects(ctx context.Context, id string) (map[string]Object, error) {
	objects, _, err := d.readObjects(ctx, `SELECT t.name,o.body FROM transfer_objects t JOIN input_objects o
 ON t.expected_sha256=o.sha256 AND t.expected_size=o.size WHERE t.transfer_id=? AND t.body IS NULL`, id)
	return objects, err
}

func (d *repository) reuseObjects(ctx context.Context, id string, objects map[string]Object) error {
	return d.transaction(ctx, nil, func(ctx context.Context, tx *sql.Tx) error {
		link, err := tx.PrepareContext(ctx, `UPDATE transfer_objects SET body=?
 WHERE transfer_id=? AND name=? AND expected_sha256=? AND expected_size=? AND body IS NULL`)
		if err != nil {
			return err
		}
		defer link.Close()
		for name, o := range objects {
			if _, err = link.ExecContext(ctx, wire.JSON(o), id, name, o.SHA256, o.Size); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *repository) ExpectedObject(ctx context.Context, id, name string) (int64, string, error) {
	var size int64
	var hash string
	err := d.QueryRowContext(ctx, "SELECT expected_size,expected_sha256 FROM transfer_objects WHERE transfer_id=? AND name=?", id, name).Scan(&size, &hash)
	return size, hash, err
}
