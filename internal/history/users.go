package history

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	ErrNameTaken = errors.New("that username is taken")
	ErrNotFound  = errors.New("not found")
)

// User is someone who can log in.
type User struct {
	ID       int64
	Username string
	Password string // argon2id hash, never the password itself
	Account  uint64
}

// CreateUser stores a new user.
func (d *DB) CreateUser(ctx context.Context, u User) (int64, error) {
	res, err := d.write.ExecContext(ctx, `INSERT INTO users (username, password, account, created) VALUES (?,?,?,?)`,
		u.Username, u.Password, int64(u.Account), time.Now().UnixMilli())
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
		return 0, ErrNameTaken
	}
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UserByName finds a user. Names ignore upper and lower case.
func (d *DB) UserByName(ctx context.Context, name string) (User, error) {
	return scanUser(d.read.QueryRowContext(ctx, `SELECT id, username, password, account FROM users WHERE username = ?`, name))
}

func scanUser(row *sql.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.Password, &u.Account)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return u, err
}

// CreateSession stores the hash of a login token and drops expired ones.
func (d *DB) CreateSession(ctx context.Context, tokenHash []byte, userID int64, expires time.Time) error {
	if _, err := d.write.ExecContext(ctx, `DELETE FROM sessions WHERE expires < ?`, time.Now().UnixMilli()); err != nil {
		return err
	}
	_, err := d.write.ExecContext(ctx, `INSERT INTO sessions VALUES (?,?,?)`, tokenHash, userID, expires.UnixMilli())
	return err
}

// UserBySession finds who a login token belongs to and when it expires.
func (d *DB) UserBySession(ctx context.Context, tokenHash []byte) (u User, expires time.Time, err error) {
	var ms int64
	err = d.read.QueryRowContext(ctx, `SELECT u.id, u.username, u.password, u.account, s.expires
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ? AND s.expires > ?`, tokenHash, time.Now().UnixMilli()).
		Scan(&u.ID, &u.Username, &u.Password, &u.Account, &ms)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return u, time.UnixMilli(ms), err
}

// DeleteSession logs a session out.
func (d *DB) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := d.write.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}
