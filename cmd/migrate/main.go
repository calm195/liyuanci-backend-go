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
	expected := flag.Int64("expect-version", -1, "仅 up 使用的预检起始版本，0 表示空库")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "迁移未完成，请指定有效操作并核对配置和依赖")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	action := flag.Arg(0)
	// 默认值仅表示未指定，显式负数不能悄悄关闭基线保护。
	hasExpected := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "expect-version" {
			hasExpected = true
		}
	})
	if hasExpected && (*expected < 0 || action != "up") {
		fmt.Fprintln(os.Stderr, "预期版本仅适用于 up 且须非负")
		return 1
	}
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
	if action == "preflight" {
		return app.RunPreflight(ctx, *path, os.Stdout)
	}
	if action == "inventory-images" || action == "inventory-storage" {
		if err := app.RunImageInventory(ctx, *path, os.Stdout, action == "inventory-storage"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if app.RunMigration(ctx, *path, action, *expected) != nil {
		fmt.Fprintln(os.Stderr, "迁移未完成，请指定有效操作并核对配置和依赖")
		return 1
	}
	return 0
}
