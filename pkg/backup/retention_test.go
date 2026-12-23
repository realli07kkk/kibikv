package backup

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestRetentionProtectsPreviousOnSameSizeCorruption(t *testing.T) {
	cfg, h := settingsFixture(t)
	now := time.Now().Unix()
	for group := 1; group <= 2; group++ {
		backupGroupFile(t, cfg.BackupSourceDirectory, group, backupRDB(t, group, now))
	}
	m := managerFixture(t, cfg, h)
	first, last := collectBackup(t, m), collectBackup(t, m)
	name := dataFile(last.ID, 2)
	b, err := m.root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 1
	if err := m.root.WriteFile(name, b, 0600); err != nil {
		t.Fatal(err)
	}
	// 常规目录巡检不应每五分钟重读全量文件。
	m.Tick(now)
	if got, err := m.Detail(last.ID); err != nil || got.State != "done" {
		t.Fatalf("尚无过期副本时触发全量复核 %v %v", got, err)
	}
	m.Tick(now + 3*86400)
	if got, err := m.Detail(last.ID); err != nil || got.State != "failed" || got.Files[1].Error != "corrupt" {
		t.Errorf("未发现等长损坏 id=%s err=%v", last.ID, err)
	}
	m.Close()
	m = managerFixture(t, cfg, h)
	m.Tick(now + 4*86400)
	for _, group := range []int{1, 2} {
		f, _, err := m.Download(t.Context(), first.ID, group)
		if err != nil {
			t.Fatalf("删除了上一套完好备份 group=%d err=%v", group, err)
		}
		f.Close()
	}
	replacement := collectBackup(t, m)
	m.Tick(now + 5*86400)
	if sets := m.View(now).Sets; len(sets) != 1 || sets[0].ID != replacement.ID {
		t.Fatalf("替换集可用后未正常清理 %+v", sets)
	}
}

func TestRetentionProtectsPreviousWhenLatestCatalogChanged(t *testing.T) {
	cfg, h := settingsFixture(t)
	now := time.Now().Unix()
	for group := 1; group <= 2; group++ {
		backupGroupFile(t, cfg.BackupSourceDirectory, group, backupRDB(t, group, now))
	}
	m := managerFixture(t, cfg, h)
	first, last := collectBackup(t, m), collectBackup(t, m)
	last.Files[0].SHA256 = first.Files[1].SHA256
	if err := m.save(last); err != nil {
		t.Fatal(err)
	}
	before, err := m.root.ReadFile(last.ID + ".json")
	if err != nil {
		t.Fatal(err)
	}
	m.Tick(now + 3*86400)
	if after, err := m.root.ReadFile(last.ID + ".json"); err != nil || !bytes.Equal(before, after) {
		t.Fatal("发现清单冲突后覆盖了磁盘记录", err)
	}
	if _, err := m.Detail(first.ID); err != nil {
		t.Fatal("替代集清单与落盘数据不符时删除了旧集", err)
	}
	if got := m.View(now); got.Available || got.Issue != "storage" {
		t.Fatal("备份清单不符时未报告存储异常")
	}
}

func TestRetentionInterruptedOrReplacedDuringCheck(t *testing.T) {
	cfg, h := settingsFixture(t)
	now := time.Now().Unix()
	for group := 1; group <= 2; group++ {
		backupGroupFile(t, cfg.BackupSourceDirectory, group, backupRDB(t, group, now))
	}
	m := managerFixture(t, cfg, h)
	id := collectBackup(t, m).ID
	m.mu.Lock()
	s := m.sets[id]
	m.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	check := m.checkReplacement(ctx, s)
	if len(check.files) != len(s.Files) {
		t.Fatal("正常文件未通过检查")
	}
	m.mu.Lock()
	m.cancelPrune = cancel
	m.interruptPruneLocked()
	m.cancelPrune = nil
	cancelled := m.acceptReplacementLocked(ctx, s, replacementCheck{})
	m.mu.Unlock()
	if cancelled || ctx.Err() == nil || m.broken {
		t.Fatal("取消清理不应导致删除或标记文件损坏")
	}
	name := dataFile(id, 1)
	if err := m.root.WriteFile(name+".new", backupRDB(t, 1, now), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.root.Rename(name+".new", name); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	accepted := m.acceptReplacementLocked(t.Context(), s, check)
	m.mu.Unlock()
	if accepted {
		t.Fatal("检查过程中替换了文件，仍允许删除旧集")
	}
}

func TestRetentionProtectsPreviousWhenLatestHasWrongSlot(t *testing.T) {
	cfg, h := settingsFixture(t)
	now := time.Now().Unix()
	for group := 1; group <= 2; group++ {
		backupGroupFile(t, cfg.BackupSourceDirectory, group, backupRDB(t, group, now))
	}
	m := managerFixture(t, cfg, h)
	first := collectBackup(t, m)
	// 文件完整且能通过哈希校验，但第二组包含了第一组的键。
	backupGroupFile(t, cfg.BackupSourceDirectory, 2, backupRDB(t, 1, now))
	last := collectBackup(t, m)
	if last.State != "done" || last.Files[1].OffSlot != 1 {
		t.Fatalf("未构造出 slot 归属错误的归档 %+v", last)
	}
	m.Tick(now + 3*86400)
	for _, id := range []string{first.ID, last.ID} {
		if _, err := m.Detail(id); err != nil {
			t.Fatalf("存在 slot 归属错误时误删了归档 %s %v", id, err)
		}
	}
}
