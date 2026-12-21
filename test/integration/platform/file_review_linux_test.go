package platform_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"golang.org/x/sys/unix"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

const uploadAttribute = "user.opengmp.upload.v1"

func checkUploadAttribute(t *testing.T, path, want string) {
	t.Helper()
	var data [128]byte
	n, err := unix.Getxattr(path, uploadAttribute, data[:])
	if want == "" {
		if !errors.Is(err, unix.ENODATA) {
			t.Fatal("未能确认上传属性缺失", err)
		}
		return
	}
	checkFile(t, err)
	if string(data[:n]) != want {
		t.Fatal("上传凭据不匹配")
	}
}

// TestFileReviewPublication 复用真实 HTTP 子进程，在恢复前独立核对发布凭据和副本。
func TestFileReviewPublication(t *testing.T) {
	for _, mode := range []string{"original", "preserved", "missing", "damaged", "oversizedAttribute", "otherFile", "otherKey", "oversizedObject"} {
		t.Run(mode, func(t *testing.T) {
			db, _ := infrastructure(t)
			f := &fileFixture{db: db, cfg: fixConfig(t.TempDir() + "/root")}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFileFixCrash$")
			cmd.Env = append(os.Environ(), "FIX_CHILD_ROOT="+f.cfg.Root, "FIX_CHILD_SCHEMA="+db.Config().ConnConfig.RuntimeParams["search_path"], "FIX_CHILD_STAGE=published")
			in, err := cmd.StdinPipe()
			checkFile(t, err)
			defer in.Close()
			out, err := cmd.StdoutPipe()
			checkFile(t, err)
			checkFile(t, cmd.Start())
			line, err := bufio.NewReader(out).ReadString('\n')
			checkFile(t, err)
			if line != "paused\n" {
				t.Fatal("未到达发布后同步点")
			}
			checkFile(t, cmd.Process.Kill())
			if cmd.Wait() == nil {
				t.Fatal("子进程未被终止")
			}
			body := "12345678"
			id := f.fixState(t, "UPLOADING", "", body, 0, 8, 0)
			key := f.key(t, id)
			if id == key {
				t.Fatal("对象键与文件编号相同")
			}
			expected := id + ":" + key
			path := filepath.Join(f.cfg.Root, "objects", key)
			checkUploadAttribute(t, path, expected)
			// 仅在独占进程退出后修改临时副本，保留原始发布对象。
			if mode != "original" {
				root := t.TempDir() + "/copy"
				checkFile(t, exec.CommandContext(ctx, "cp", "-a", f.cfg.Root, root).Run())
				f.cfg.Root = root
				path = filepath.Join(root, "objects", key)
				checkUploadAttribute(t, path, expected)
				switch mode {
				case "missing":
					checkFile(t, unix.Removexattr(path, uploadAttribute))
					expected = ""
				case "damaged":
					expected = "broken"
				case "oversizedAttribute":
					expected += "!"
				case "otherFile":
					expected = uuid.NewV4().String() + ":" + key
				case "otherKey":
					expected = id + ":" + uuid.NewV4().String()
				case "oversizedObject":
					body += "9"
					checkFile(t, os.WriteFile(path, []byte(body), 0600))
				}
				if expected != "" && expected != id+":"+key {
					checkFile(t, unix.Setxattr(path, uploadAttribute, []byte(expected), unix.XATTR_REPLACE))
				}
			}
			checkUploadAttribute(t, path, expected)
			for range 2 {
				o := f.restart(t)
				if mode == "original" || mode == "preserved" {
					f.fixState(t, "FAILED", "interrupted", "", 0, 0, 0)
				} else {
					f.fixState(t, "UPLOADING", "", body, 0, 8, 0)
					checkUploadAttribute(t, path, expected)
				}
				checkFile(t, o.Close())
			}
		})
	}
}

// TestFileReviewConflict 核对旧冲突和丢失标记的同尺寸原件，在线与重启都不得删除。
func TestFileReviewConflict(t *testing.T) {
	for _, mode := range []string{"lost", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			db, rdb := infrastructure(t)
			f := fixApp(t, db, rdb, fixConfig(t.TempDir()+"/root"), fixStore{original: "x"})
			f.exec(t, "UPDATE users SET role='admin'")
			reason := ""
			if mode == "legacy" {
				reason = "exists"
				f.exec(t, "ALTER TABLE files ADD CONSTRAINT block_failure CHECK(status<>'FAILED')")
			} else {
				f.exec(t, "ALTER TABLE files ADD CONSTRAINT block_failure CHECK(failure_code IS NULL)")
			}
			f.post(t, "new", "12345678", "", "", 503)
			f.exec(t, "ALTER TABLE files DROP CONSTRAINT block_failure")
			id := f.fixState(t, "UPLOADING", reason, "x", 0, 8, 0)
			path := filepath.Join(f.cfg.Root, "objects", f.key(t, id))
			for range 2 {
				checkUploadAttribute(t, path, "")
				f.api(t, "POST", "/admin/files/"+id+"/recover", "", 409)
				f.fixState(t, "UPLOADING", reason, "x", 0, 8, 0)
			}
			f.stop(t)
			for range 2 {
				o := f.restart(t)
				if mode == "legacy" {
					f.fixState(t, "FAILED", "exists", "x", 0, 0, 0)
				} else {
					f.fixState(t, "UPLOADING", "", "x", 0, 8, 0)
				}
				checkUploadAttribute(t, path, "")
				checkFile(t, o.Close())
			}
		})
	}
}

// TestFileReviewReady 验证历史无属性 READY 的合法读取和删除不受中断上传规则影响。
func TestFileReviewReady(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	path := filepath.Join(f.cfg.Root, "objects", f.key(t, id))
	checkFile(t, unix.Removexattr(path, uploadAttribute))
	checkUploadAttribute(t, path, "")
	if string(f.send(t, "GET", "/"+id+"/content", "", 200).body) != "abc" {
		t.Fatal("旧文件读取错误")
	}
	f.send(t, "DELETE", "/"+id, "", 204)
	f.fixState(t, "DELETED", "", "", 0, 0, 0)
}

// TestFileReviewQuota 逐一核对配额竞争的 HTTP 响应与落盘结果。
func TestFileReviewQuota(t *testing.T) {
	f := filesApp(t, func(c *config.File) { c.PerUser = 8; c.Quota = 8 })
	typ, body := formFile("a", "abcd", "")
	h := f.headers.Clone()
	h.Set("Content-Type", typ)
	h.Set("X-File-Size", "4")
	start := make(chan struct{})
	results := make(chan response, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			<-start
			r, err := projectRequest(f.client, "POST", f.base, h, body)
			if err != nil {
				t.Error(err)
			}
			results <- r
		})
	}
	close(start)
	wg.Wait()
	close(results)
	seen := map[string]bool{}
	for r := range results {
		switch r.status {
		case 201:
			id := meta(t, r).ID
			seen[id] = true
			if string(f.send(t, "GET", "/"+id+"/content", "", 200).body) != "abcd" {
				t.Fatal("成功响应与对象不符")
			}
		case 409:
			expectProjectError(t, r, "file_quota_exceeded")
		default:
			t.Fatalf("意外响应 %d", r.status)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("成功文件数 %d", len(seen))
	}
	f.assertDB(t, "SELECT count(*)=2 AND bool_and(status='READY' AND size_bytes=4 AND reserved_bytes=0) FROM files")
	f.usage(t, 8, 0)
	for dir, want := range map[string]int{"objects": 3, "tmp": 0} {
		entries, err := os.ReadDir(filepath.Join(f.cfg.Root, dir))
		checkFile(t, err)
		if len(entries) != want {
			t.Errorf("%s 目录项数 %d，期望 %d", dir, len(entries), want)
		}
	}
}

// TestFileReviewTimeout 核对上传读期限与非上传期限的错误码区别。
func TestFileReviewTimeout(t *testing.T) {
	f := filesApp(t, func(c *config.File) { c.Timeout = time.Second })
	c := f.stalled(t)
	defer c.Close()
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	checkFile(t, err)
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	checkFile(t, err)
	if r.StatusCode != 408 || !strings.Contains(string(b), "upload_timeout") {
		t.Fatalf("上传期限响应错误，状态 %d", r.StatusCode)
	}
	f.waitUsage(t, 0)
	// 请求上下文与套接字使用同一截止时间，先到达的错误决定内部原因。
	var reason string
	checkFile(t, f.db.QueryRow(t.Context(), "SELECT failure_code FROM files").Scan(&reason))
	if reason != "upload_failed" && reason != "multipart" {
		t.Fatalf("未预期的超时原因 %q", reason)
	}
	f.fixState(t, "FAILED", reason, "", 0, 0, 0)
}

// TestFileReviewInterruptedDownload 在打开后截短隔离对象，检查首块之后没有追加错误正文。
func TestFileReviewInterruptedDownload(t *testing.T) {
	const block = 64 << 10
	f := filesApp(t, func(c *config.File) { c.MaxSize = 2 * block; c.Quota = c.MaxSize })
	id := f.upload(t, strings.Repeat("a", 2*block))
	path := filepath.Join(f.cfg.Root, "objects", f.key(t, id))
	f.objects.readStarted = make(chan struct{})
	f.objects.resumeRead = make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		r, err := f.client.Get(f.base + "/" + id + "/content")
		if err != nil {
			t.Error(err)
			return
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		if r.StatusCode != 200 || !errors.Is(err, io.ErrUnexpectedEOF) || string(b) != strings.Repeat("a", block) {
			t.Errorf("中断下载状态 %d，已读 %d，错误 %v", r.StatusCode, len(b), err)
		}
	}()
	select {
	case <-f.objects.readStarted:
		err := os.Truncate(path, block)
		close(f.objects.resumeRead)
		checkFile(t, err)
	case <-time.After(3 * time.Second):
		close(f.objects.resumeRead)
		t.Fatal("未进入读取")
	}
	<-done
	f.usage(t, 2*block, 0)
}
