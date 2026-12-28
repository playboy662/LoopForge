package repo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agentflow/internal/credcrypt"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const activeFiles = "file-storage"

var (
	ErrFileStorage  = errors.New("文件存储不可用，请检查地址、桶、凭据和平台密钥")
	ErrFileSettings = errors.New("文件存储参数不合法，初次配置、切换地址或桶时需同时填写两项密钥")
)

type FileStorageInput struct {
	Endpoint  string `json:"endpoint"`
	Bucket    string `json:"bucket"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
}

type FileStorageView struct {
	Enabled               bool   `json:"enabled"`
	Endpoint              string `json:"endpoint"`
	Bucket                string `json:"bucket"`
	CredentialsConfigured bool   `json:"credentialsConfigured"`
}

type fileTarget struct {
	Endpoint string
	Bucket   string
	Sealed   string
}

func fileID() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

func fileEndpoint(s, bucket string) (*url.URL, error) {
	u, e := url.Parse(strings.ToLower(s))
	if e != nil || u.Hostname() == "" || len(s) > 512 || u.User != nil || u.Scheme != "http" && u.Scheme != "https" || u.Path != "" && u.Path != "/" || strings.ContainsAny(s, "?#%") || strings.HasSuffix(u.Host, ":") || s3utils.CheckValidBucketNameStrict(bucket) != nil {
		return nil, ErrFileSettings
	}
	if p := u.Port(); p != "" {
		n, e := strconv.ParseUint(p, 10, 16)
		if e != nil || n == 0 {
			return nil, ErrFileSettings
		}
	}
	host := u.Hostname()
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, ErrFileSettings
	}
	if ip := net.ParseIP(host); ip != nil && !allowedFileIP(ip, u.Scheme == "https") {
		return nil, ErrFileSettings
	}
	u.Path = ""
	return u, nil
}

func allowedFileIP(ip net.IP, tls bool) bool {
	return ip.IsGlobalUnicast() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && (tls || ip.IsPrivate())
}

// Validate each resolved address just before connecting. Never use an ambient
// proxy, cloud identity or redirects to a different origin.
func fileClient(in FileStorageInput) (*minio.Client, error) {
	u, e := fileEndpoint(in.Endpoint, in.Bucket)
	if e != nil {
		return nil, e
	}
	secure := u.Scheme == "https"
	dial := net.Dialer{Timeout: 4 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil || !allowedFileIP(net.ParseIP(host), secure) {
			return ErrFileSettings
		}
		return nil
	}}
	tr := &http.Transport{DialContext: dial.DialContext, ResponseHeaderTimeout: 15 * time.Second, TLSHandshakeTimeout: 5 * time.Second, IdleConnTimeout: 10 * time.Second, MaxIdleConnsPerHost: 2, DisableCompression: true}
	c, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(in.AccessKey, in.SecretKey, ""), Secure: secure, BucketLookup: minio.BucketLookupPath, Transport: tr, Region: "us-east-1", MaxRetries: 3})
	if err != nil {
		return nil, ErrFileSettings
	}
	return c, nil
}

func activeFileID(db *gorm.DB) (string, error) {
	var row platformSettingsRow
	err := db.Where("id = ?", activeFiles).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	var id string
	if err != nil || json.Unmarshal(row.Payload, &id) != nil || len(id) != 32 {
		return "", ErrFileStorage
	}
	return id, nil
}

func storedTarget(db *gorm.DB, id string) (fileTarget, error) {
	var row platformSettingsRow
	var t fileTarget
	if len(id) != 32 || db.Where("id = ?", activeFiles+"-"+id).Take(&row).Error != nil || json.Unmarshal(row.Payload, &t) != nil || !credcrypt.IsSealed(t.Sealed) {
		return fileTarget{}, ErrFileStorage
	}
	if _, err := fileEndpoint(t.Endpoint, t.Bucket); err != nil {
		return fileTarget{}, ErrFileStorage
	}
	return t, nil
}

func (t fileTarget) aad(id string) string {
	return "loopforge/files/v1\x00" + id + "\x00" + t.Endpoint + "\x00" + t.Bucket
}
func (t fileTarget) credentials(users *UsersRepo, id string) (FileStorageInput, error) {
	data, err := users.credentialKeyring().Open(t.Sealed, t.aad(id))
	if err != nil {
		return FileStorageInput{}, ErrFileStorage
	}
	defer clear(data)
	var pair [2]string
	if json.Unmarshal(data, &pair) != nil || pair[0] == "" || pair[1] == "" {
		return FileStorageInput{}, ErrFileStorage
	}
	return FileStorageInput{t.Endpoint, t.Bucket, pair[0], pair[1]}, nil
}
func (r *PlatformSettingsRepo) FileStorage(ctx context.Context) (FileStorageView, error) {
	db := r.DB.WithContext(ctx)
	id, e := activeFileID(db)
	if e != nil || id == "" {
		return FileStorageView{}, e
	}
	t, e := storedTarget(db, id)
	if e != nil {
		return FileStorageView{}, e
	}
	return FileStorageView{true, t.Endpoint, t.Bucket, true}, nil
}
func (r *PlatformSettingsRepo) DisableFileStorage(ctx context.Context) error {
	return r.DB.WithContext(ctx).Where("id = ?", activeFiles).Delete(&platformSettingsRow{}).Error
}

// Exercise the actual object permissions, without creating a bucket or
// altering its policy. Only this random probe is ever removed.
func probeFiles(ctx context.Context, in FileStorageInput) error {
	c, e := fileClient(in)
	if e != nil {
		return e
	}
	name := "loopforge/probe/" + fileID()
	value := []byte(fileID())
	if _, e = c.PutObject(ctx, in.Bucket, name, bytes.NewReader(value), int64(len(value)), minio.PutObjectOptions{}); e != nil {
		return ErrFileStorage
	}
	body, _, _, readErr := (minio.Core{Client: c}).GetObject(ctx, in.Bucket, name, minio.GetObjectOptions{})
	var got []byte
	if readErr == nil {
		got, readErr = io.ReadAll(io.LimitReader(body, int64(len(value))+1))
		body.Close()
	}
	clean, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if c.RemoveObject(clean, in.Bucket, name, minio.RemoveObjectOptions{}) != nil || readErr != nil || !bytes.Equal(got, value) {
		return ErrFileStorage
	}
	return nil
}

// Keep immutable versions separate from the public URL and from the active
// pointer. Clearing the pointer must not strand existing files.
func (r *PlatformSettingsRepo) ConfigureFileStorage(ctx context.Context, in FileStorageInput, test bool) (FileStorageView, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	db := r.DB.WithContext(ctx)
	var out FileStorageView
	u, e := fileEndpoint(in.Endpoint, in.Bucket)
	if e != nil {
		return out, e
	}
	in.Endpoint = u.String()
	reuse := in.AccessKey == "" && in.SecretKey == ""
	id := fileID()
	if reuse {
		id, e = activeFileID(db)
		if e != nil {
			return out, e
		}
		if id == "" {
			return out, ErrFileSettings
		}
		t, e := storedTarget(db, id)
		if e != nil {
			return out, e
		}
		if in.Endpoint != t.Endpoint || in.Bucket != t.Bucket {
			return out, ErrFileSettings
		}
		in, e = t.credentials(r.users, id)
		if e != nil {
			return out, e
		}
	}
	if strings.TrimSpace(in.AccessKey) == "" || strings.TrimSpace(in.SecretKey) == "" || len(in.AccessKey) > 256 || len(in.SecretKey) > 1024 || strings.ContainsAny(in.AccessKey+in.SecretKey, "\r\n\x00") {
		return out, ErrFileSettings
	}
	t := fileTarget{Endpoint: in.Endpoint, Bucket: in.Bucket}
	if !test && !reuse {
		raw, _ := json.Marshal([2]string{in.AccessKey, in.SecretKey})
		t.Sealed, e = r.users.credentialKeyring().Seal(raw, t.aad(id))
		clear(raw)
		if e != nil {
			return out, ErrFileStorage
		}
	}
	if e = probeFiles(ctx, in); e != nil {
		return out, e
	}
	if test {
		return out, nil
	}
	if reuse {
		current, e := activeFileID(db)
		if e != nil || current != id {
			return out, ErrFileSettings
		}
	} else {
		now := time.Now().UTC()
		raw, _ := json.Marshal(t)
		pointer, _ := json.Marshal(id)
		e = db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&platformSettingsRow{ID: activeFiles + "-" + id, Payload: raw, Updated: &now}).Error; err != nil {
				return err
			}
			return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.AssignmentColumns([]string{"payload", "updated_at"})}).Create(&platformSettingsRow{ID: activeFiles, Payload: pointer, Updated: &now}).Error
		})
		if e != nil {
			return out, ErrFileStorage
		}
	}
	return FileStorageView{true, in.Endpoint, in.Bucket, true}, nil
}
