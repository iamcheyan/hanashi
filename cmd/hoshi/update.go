package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/iamcheyan/hoshi/internal/terminal"
	"github.com/iamcheyan/hoshi/internal/update"
)

func (a *app) installUpdate(ctx context.Context) error {
	checking := a.tr("正在检查更新", "Checking for updates", "更新を確認中")
	progress := terminal.NewProgress(a.out, checking)
	var result bytes.Buffer
	err := update.Run(ctx, version, &result, func(stage update.Stage, done, total int64) {
		label := checking
		switch stage {
		case update.Checksums:
			label = a.tr("正在获取校验文件", "Fetching checksums", "チェックサムを取得中")
		case update.Downloading:
			label = a.tr("正在下载更新", "Downloading update", "更新をダウンロード中")
		case update.Verifying:
			label = a.tr("正在验证更新", "Verifying update", "更新を検証中")
		case update.Installing:
			label = a.tr("正在安装更新", "Installing update", "更新をインストール中")
		}
		progress.Set(label, done, total)
	})
	progress.Close()
	if errors.Is(ctx.Err(), context.Canceled) && err != nil {
		return errors.New(a.tr("已取消更新。", "Update cancelled.", "更新をキャンセルしました。"))
	}
	if result.Len() > 0 {
		fmt.Fprint(a.out, result.String())
	}
	return err
}
