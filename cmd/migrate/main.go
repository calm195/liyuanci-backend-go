// migrate 保留显式DDL操作和信号边界，普通启动不调用迁移宿主。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/calm195/liyuanci-backend-go/internal/app"
)

func main() { os.Exit(run()) }

func run() int {
	path := flag.String("config", "configs/development.yaml", "与API相同的环境覆盖YAML")
	manifest := flag.String("manifest", "", "旧图转换必须显式指定的私有清单路径")
	quiesced := flag.Bool("quiesced", false, "确认已暂停图片写入、归属变更和清理任务")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "迁移未完成，请指定有效操作并核对配置和依赖")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	action := flag.Arg(0)
	switch action {
	case "prepare-image-conversion", "switch-image-conversion", "rollback-image-conversion", "discard-image-conversion":
		if err := app.RunImageConversion(ctx, *path, action, *manifest, *quiesced); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if *manifest != "" || *quiesced {
		fmt.Fprintln(os.Stderr, "迁移清单和停写确认仅适用于旧图转换操作")
		return 1
	}
	if action == "inventory-images" {
		if err := app.RunImageInventory(ctx, *path, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if app.RunMigration(ctx, *path, action) != nil {
		fmt.Fprintln(os.Stderr, "迁移未完成，请指定有效操作并核对配置和依赖")
		return 1
	}
	return 0
}
