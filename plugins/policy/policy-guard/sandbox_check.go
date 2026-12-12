// 本文件:工具级/ep 执行器级裁决入口 + 默认策略构造函数。
package policyguard

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// CheckTool pre-execute 工具级策略(按工具名,不解析参数——命令型工具一律按模式处理)。
func (p *SandboxPolicy) CheckTool(name string) error {
	return p.checkTool(context.Background(), name)
}

// CheckToolCtx 同 CheckTool,档位按这次调用所属会话取(会话档 + 角色收紧 + 快照)。
func (p *SandboxPolicy) CheckToolCtx(ctx context.Context, name string) error {
	return p.checkTool(ctx, name)
}

func (p *SandboxPolicy) checkTool(ctx context.Context, name string) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	switch p.effectiveModeWith(ctx) {
	case sdk.SandboxReadOnly:
		if isExecutor(name) {
			return fmt.Errorf("sandbox: read-only 拒绝执行器类工具 %q", name)
		}
		return nil
	case sdk.SandboxFullAccess:
		return nil
	default: // workspace-write
		return nil
	}
}

// isExecutor 判定命令/执行器类工具。
//
// `powershell`(NOND-W1b,Windows 侧执行器)与 shell 同类,同样**不在这里**按路径参数
// 解析命令文本 —— 它走 `powershellCmdPaths` 那一支(见 CheckExecutorCommandAt),
// 否则值级兜底会把命令里的绝对路径当普通参数路径裁掉(read-only 档会误拒,
// 而更大的问题是**写**目标走不到 PowerShell 专用的扫描器)。
func isExecutor(name string) bool {
	switch name {
	case "shell", "powershell", "run_code", "lisp_eval", "bash":
		return true
	}
	return false
}

// CheckExecutorCommandAt 按工具名选对应的写目标扫描器裁决一次命令。
//
// 为什么在这里分派而不是让调用方各自判断:「哪个工具用哪套语法」是**策略层**的知识
// (漏一处 = 一个执行器没有写裁决),集中在一行 switch 里最容易在新增执行器时被看见。
func (p *SandboxPolicy) CheckExecutorCommandAt(root, name, cmd string) error {
	return p.checkExecutorCommandAt(context.Background(), root, name, cmd)
}

// CheckExecutorCommandAtCtx 同 CheckExecutorCommandAt,档位按这次调用所属会话取。
func (p *SandboxPolicy) CheckExecutorCommandAtCtx(ctx context.Context, root, name, cmd string) error {
	return p.checkExecutorCommandAt(ctx, root, name, cmd)
}

func (p *SandboxPolicy) checkExecutorCommandAt(ctx context.Context, root, name, cmd string) error {
	if strings.TrimSpace(cmd) == "" {
		return nil
	}
	if name != "powershell" {
		return p.checkShellCommandAt(ctx, root, cmd)
	}
	p.mu.RLock()
	mode := p.effectiveModeWith(ctx)
	p.mu.RUnlock()
	if mode == sdk.SandboxFullAccess {
		return nil
	}
	if root == "" {
		root = p.Root()
	}
	for _, pth := range powershellCmdPaths(cmd) {
		if !pth.Write {
			if err := checkShellReadToken(root, pth.Path); err != nil {
				return err
			}
			continue
		}
		if pth.Unresolvable {
			return fmt.Errorf("sandbox: powershell 命令含无法裁决的写目标 %q(含 $ 变量/子表达式/通配/调用表达式);"+
				"请改写为确定路径,或切 /sandbox full 后自行确认", pth.Path)
		}
		if err := p.validatePathAt(ctx, root, pth.Path, surfaceShell); err != nil {
			return fmt.Errorf("sandbox: powershell 命令写目标被拒(%s): %w", pth.Path, err)
		}
	}
	return nil
}

// workspaceRoot 工作区根:启动 cwd(后续支持 workspace_root 配置覆盖)。
func workspaceRoot() string {
	wd, _ := os.Getwd()
	return wd
}

// DefaultSandbox 供测试直接构造(workspace-write 默认档;sync 关闭,联动不干扰单测)。
func DefaultSandbox(root string) *SandboxPolicy {
	return &SandboxPolicy{root: root, mode: sdk.SandboxWorkspace, sync: false}
}
