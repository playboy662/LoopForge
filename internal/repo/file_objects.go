package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The five owning tables store only an opaque object ID. An empty ID always
// means the historical SQL representation, independent of today's setting.
type fileObjectRow struct {
	ID        string    `gorm:"primaryKey;size:32;not null;default:'';comment:随机对象编号"`
	Target    string    `gorm:"size:32;not null;default:'';comment:加密存储配置版本"`
	Size      int64     `gorm:"not null;default:0;comment:正文长度"`
	Digest    string    `gorm:"size:64;not null;default:'';comment:正文 SHA256"`
	Refs      int64     `gorm:"index:idx_file_reap,priority:1;not null;default:0;comment:引用数，零表示待清理"`
	UpdatedAt time.Time `gorm:"index:idx_file_reap,priority:2;type:datetime;not null;default:CURRENT_TIMESTAMP;comment:最后变更时间"`
}

func (fileObjectRow) TableName() string { return "file_objects" }
func (o fileObjectRow) key() string     { return "loopforge/objects/" + o.ID }

type fileBatch struct {
	users     *UsersRepo
	target    *string
	uploaded  []fileObjectRow
	released  bool
	published bool
}
type fileBatchKey struct{}

func batch(tx *gorm.DB) *fileBatch { return tx.Statement.Context.Value(fileBatchKey{}).(*fileBatch) }
func (b *fileBatch) current(db *gorm.DB) (string, error) {
	if b.target == nil {
		id, err := activeFileID(db)
		if err != nil {
			return "", err
		}
		b.target = &id
	}
	return *b.target, nil
}

func fileTransaction(db *gorm.DB, users *UsersRepo, fn func(*gorm.DB) error, opts ...*sql.TxOptions) error {
	b := &fileBatch{users: users}
	defer b.cleanup(db)
	err := db.WithContext(context.WithValue(db.Statement.Context, fileBatchKey{}, b)).Transaction(fn, opts...)
	if err == nil {
		b.published = true
	}
	return err
}

// Never interpret a failed commit response as proof of rollback. An insert
// that cannot replace a published manifest makes orphan cleanup safe on retry.
func (b *fileBatch) cleanup(db *gorm.DB) {
	if !b.released && len(b.uploaded) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db = db.WithContext(ctx)
	if !b.published {
		for _, o := range b.uploaded {
			o.Refs = 0
			if db.Clauses(clause.OnConflict{DoNothing: true}).Create(&o).Error != nil {
				return
			}
		}
	}
	var rows []fileObjectRow
	if db.Where("refs = 0").Order("updated_at,id").Limit(64).Find(&rows).Error != nil {
		return
	}
	for _, o := range rows {
		if ctx.Err() != nil {
			return
		}
		c, bucket, err := objectClient(db, b.users, o.Target)
		if err == nil && c.RemoveObject(ctx, bucket, o.key(), minio.RemoveObjectOptions{}) == nil {
			db.Where("id = ? AND refs = 0", o.ID).Delete(&fileObjectRow{})
		} else {
			// Reattempt on a later mutation without blocking other buckets forever.
			db.Model(&fileObjectRow{}).Where("id = ? AND refs = 0", o.ID).Update("updated_at", time.Now().UTC())
		}
	}
}
func releaseFiles(tx *gorm.DB, table, where string, args ...any) error {
	var ids []string
	if err := tx.Table(table).Where(where, args...).Where("object_id <> ''").Clauses(clause.Locking{Strength: "UPDATE"}).Order("object_id").Pluck("object_id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		result := tx.Model(&fileObjectRow{}).Where("id = ? AND refs > 0", id).Update("refs", gorm.Expr("refs - 1"))
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrFileStorage
		}
		batch(tx).released = true
	}
	return nil
}

func objectClient(db *gorm.DB, users *UsersRepo, id string) (*minio.Client, string, error) {
	t, err := storedTarget(db, id)
	if err != nil {
		return nil, "", err
	}
	in, err := t.credentials(users, id)
	if err != nil {
		return nil, "", err
	}
	c, err := fileClient(in)
	return c, t.Bucket, err
}

// Preserve an upstream error even if the SDK interprets an unexpected EOF
// as a normal short final multipart chunk.
type fileSource struct {
	io.Reader
	failure error
}

func (s *fileSource) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err != nil && err != io.EOF {
		s.failure = err
		return n, ErrFileStorage
	}
	return n, err
}

func (b *fileBatch) upload(db *gorm.DB, src io.Reader, max int64) (fileObjectRow, error) {
	var o fileObjectRow
	id, err := b.current(db)
	if err != nil || id == "" {
		return o, err
	}
	c, bucket, err := objectClient(db, b.users, id)
	if err != nil {
		return o, err
	}
	o = fileObjectRow{ID: fileID(), Target: id, Refs: 1}
	b.uploaded = append(b.uploaded, o)
	ctx, cancel := context.WithTimeout(db.Statement.Context, 5*time.Minute)
	defer cancel()
	h := sha256.New()
	limited := &io.LimitedReader{R: src, N: max + 1}
	stream := &fileSource{Reader: io.TeeReader(limited, h)}
	size := int64(-1)
	switch v := src.(type) {
	case *bytes.Reader:
		size = int64(v.Len())
	case *strings.Reader:
		size = int64(v.Len())
	}
	if size > max {
		return o, errFileLimit
	}
	info, err := c.PutObject(ctx, bucket, o.key(), stream, size, minio.PutObjectOptions{PartSize: 8 << 20, NumThreads: 1})
	if stream.failure != nil {
		return o, stream.failure
	}
	if limited.N == 0 {
		return o, errFileLimit
	}
	if err != nil || info.Size != max+1-limited.N || size >= 0 && size != info.Size {
		return o, ErrFileStorage
	}
	o.Size = info.Size
	o.Digest = hex.EncodeToString(h.Sum(nil))
	return o, nil
}

var errFileLimit = errors.New("文件超过存储上限")

func (b *fileBatch) save(tx *gorm.DB, src io.Reader, max int64) (fileObjectRow, error) {
	o, err := b.upload(tx, src, max)
	if err != nil || o.ID == "" {
		return o, err
	}
	return o, tx.Create(&o).Error
}

func lookupObject(db *gorm.DB, id string, max int64) (fileObjectRow, error) {
	var o fileObjectRow
	if db.Where("id = ? AND refs > 0", id).Take(&o).Error != nil || o.ID != id || o.Size < 0 || o.Size > max || len(o.Digest) != 64 {
		return o, ErrFileStorage
	}
	return o, nil
}
func (o fileObjectRow) open(db *gorm.DB, users *UsersRepo) (io.ReadCloser, error) {
	c, bucket, err := objectClient(db, users, o.Target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(db.Statement.Context, 5*time.Minute)
	body, info, _, err := (minio.Core{Client: c}).GetObject(ctx, bucket, o.key(), minio.GetObjectOptions{})
	if err != nil || info.Size != o.Size {
		cancel()
		if body != nil {
			body.Close()
		}
		return nil, ErrFileStorage
	}
	return &verifiedFile{body: body, cancel: cancel, left: o.Size, digest: o.Digest, h: sha256.New()}, nil
}

type verifiedFile struct {
	body   io.ReadCloser
	cancel context.CancelFunc
	left   int64
	digest string
	h      hash.Hash
}

func (r *verifiedFile) Read(p []byte) (int, error) {
	n, e := r.body.Read(p)
	r.h.Write(p[:n])
	r.left -= int64(n)
	if (e != nil && e != io.EOF) || r.left < 0 || e == io.EOF && r.left != 0 || r.left == 0 && hex.EncodeToString(r.h.Sum(nil)) != r.digest {
		return 0, ErrFileStorage
	}
	return n, e
}
func (r *verifiedFile) Close() error {
	defer r.cancel()
	if r.body.Close() != nil {
		return ErrFileStorage
	}
	return nil
}

const maxAssetBytes = 1<<24 - 1 // MEDIUMBLOB
func loadAsset(db *gorm.DB, users *UsersRepo, id string, data *[]byte) error {
	if id == "" {
		return nil
	}
	o, err := lookupObject(db, id, maxAssetBytes)
	if err != nil {
		return err
	}
	body, err := o.open(db, users)
	if err != nil {
		return err
	}
	defer body.Close()
	v, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	*data = v
	return nil
}
func saveAsset(tx *gorm.DB, id *string, data *[]byte) error {
	b := batch(tx)
	if *id != "" {
		target, e := b.current(tx)
		if e != nil {
			return e
		}
		o, e := lookupObject(tx, *id, maxAssetBytes)
		if e != nil {
			return e
		}
		if o.Target != target {
			// New copies follow the current destination, including a return to SQL.
			if e := loadAsset(tx, b.users, *id, data); e != nil {
				return e
			}
			*id = ""
		} else {
			// An existing immutable file can be pinned by another issue or run.
			result := tx.Model(&fileObjectRow{}).Where("id = ? AND refs > 0", *id).Update("refs", gorm.Expr("refs + 1"))
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrFileStorage
			}
			return nil
		}
	}
	obj, e := b.save(tx, bytes.NewReader(*data), maxAssetBytes)
	if e != nil {
		return e
	}
	if obj.ID != "" {
		*id = obj.ID
		*data = nil
	}
	return nil
}
