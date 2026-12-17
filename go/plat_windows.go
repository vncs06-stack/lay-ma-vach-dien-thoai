//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
)

func hideWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

func openPath(p string) error {
	c := exec.Command("rundll32", "url.dll,FileProtocolHandler", p)
	return c.Start()
}

func showInFolder(p string) error { return exec.Command("explorer", "/select,", p).Start() }

// Toast của Windows 10/11 gọi qua PowerShell (có sẵn trong máy), chạy ẩn, không cần cài thêm.
const toastScript = `[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] | Out-Null
$t=[Security.SecurityElement]::Escape($env:MV_T); $b=[Security.SecurityElement]::Escape($env:MV_B)
$l=[Security.SecurityElement]::Escape($env:MV_L); $p=[Security.SecurityElement]::Escape($env:MV_P)
if($env:MV_S -eq '1'){$a='<audio src="ms-winsoundevent:Notification.Default"/>'}else{$a='<audio silent="true"/>'}
$act=''
if($p){$act="<actions><action content='Mở PDF' arguments='$p' activationType='protocol'/></actions>"}
$x="<toast launch='$l' activationType='protocol'><visual><binding template='ToastGeneric'><text>$t</text><text>$b</text></binding></visual>$act$a</toast>"
$d=New-Object Windows.Data.Xml.Dom.XmlDocument
$d.LoadXml($x)
$n=New-Object Windows.UI.Notifications.ToastNotification($d)
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe').Show($n)
`

func showToast(title, body, launch, pdfURL string, sound bool) error {
	u16 := utf16.Encode([]rune(toastScript))
	b := make([]byte, 0, len(u16)*2)
	for _, c := range u16 {
		b = append(b, byte(c), byte(c>>8))
	}
	enc := base64.StdEncoding.EncodeToString(b)
	c := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", enc)
	snd := "0"
	if sound {
		snd = "1"
	}
	c.Env = append(os.Environ(), "MV_T="+title, "MV_B="+body, "MV_L="+launch, "MV_P="+pdfURL, "MV_S="+snd)
	hideWindow(c)
	return c.Start()
}

// Hộp thoại chọn thư mục của Windows (gọi từ PowerShell, luôn hiện phía trên cùng). Trả về (đường dẫn, đã hủy, lỗi).
const pickScript = `[Console]::OutputEncoding=[Text.Encoding]::UTF8
$ok=$false
try {
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class MvPick {
  [ComImport, Guid("DC1C5A9C-E88A-4dde-A5A1-60F82A20AEF7")] class FileOpenDialogRCW {}
  [ComImport, Guid("43826d1e-e718-42ee-bc55-a1e261c37bfe"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IShellItem {
    void BindToHandler(IntPtr pbc, ref Guid bhid, ref Guid riid, out IntPtr ppv);
    void GetParent(out IShellItem ppsi);
    void GetDisplayName(uint sigdnName, out IntPtr ppszName);
    void GetAttributes(uint sfgaoMask, out uint psfgaoAttribs);
    void Compare(IShellItem psi, uint hint, out int piOrder);
  }
  [ComImport, Guid("42f85136-db7e-439c-85f1-e4075d135fc8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IFileDialog {
    [PreserveSig] int Show(IntPtr parent);
    void SetFileTypes(uint c, IntPtr r);
    void SetFileTypeIndex(uint i);
    void GetFileTypeIndex(out uint i);
    void Advise(IntPtr p, out uint c);
    void Unadvise(uint c);
    void SetOptions(uint fos);
    void GetOptions(out uint fos);
    void SetDefaultFolder(IShellItem psi);
    void SetFolder(IShellItem psi);
    void GetFolder(out IShellItem ppsi);
    void GetCurrentSelection(out IShellItem ppsi);
    void SetFileName([MarshalAs(UnmanagedType.LPWStr)] string n);
    void GetFileName([MarshalAs(UnmanagedType.LPWStr)] out string n);
    void SetTitle([MarshalAs(UnmanagedType.LPWStr)] string t);
    void SetOkButtonLabel([MarshalAs(UnmanagedType.LPWStr)] string t);
    void SetFileNameLabel([MarshalAs(UnmanagedType.LPWStr)] string t);
    void GetResult(out IShellItem ppsi);
  }
  [DllImport("shell32.dll", CharSet=CharSet.Unicode, PreserveSig=false)]
  static extern void SHCreateItemFromParsingName(string path, IntPtr pbc, ref Guid riid, out IShellItem ppv);
  [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
  [DllImport("ole32.dll")] static extern void CoTaskMemFree(IntPtr p);
  public static string Pick(string start, string title) {
    IFileDialog d = (IFileDialog)new FileOpenDialogRCW();
    uint o; d.GetOptions(out o);
    d.SetOptions(o | 0x20 | 0x40 | 0x1000);
    d.SetTitle(title);
    d.SetOkButtonLabel("Chọn thư mục này");
    if (!string.IsNullOrEmpty(start) && System.IO.Directory.Exists(start)) {
      Guid g = new Guid("43826d1e-e718-42ee-bc55-a1e261c37bfe"); IShellItem si;
      SHCreateItemFromParsingName(start, IntPtr.Zero, ref g, out si);
      d.SetFolder(si);
    }
    int hr = d.Show(GetForegroundWindow());
    if (unchecked((uint)hr) == 0x800704C7) return null;
    if (hr != 0) Marshal.ThrowExceptionForHR(hr);
    IShellItem r; d.GetResult(out r);
    IntPtr p; r.GetDisplayName(0x80058000, out p);
    string s = Marshal.PtrToStringUni(p); CoTaskMemFree(p); return s;
  }
}
'@
$ok=$true
} catch { $ok=$false }
if($ok){
  try { $r=[MvPick]::Pick($env:MV_START,$env:MV_D); if($r){Write-Output ('OK|'+$r)}else{Write-Output 'CANCEL'}; exit 0 } catch { }
}
Add-Type -AssemblyName System.Windows.Forms
$f=New-Object System.Windows.Forms.FolderBrowserDialog
$f.Description=$env:MV_D
$f.ShowNewFolderButton=$true
if($env:MV_START -and (Test-Path -LiteralPath $env:MV_START)){$f.SelectedPath=$env:MV_START}
$o=New-Object System.Windows.Forms.Form
$o.TopMost=$true; $o.ShowInTaskbar=$false; $o.StartPosition='CenterScreen'; $o.Opacity=0; $o.Show()
$r=$f.ShowDialog($o); $o.Close()
if($r -eq [System.Windows.Forms.DialogResult]::OK){Write-Output ('OK|'+$f.SelectedPath)}else{Write-Output 'CANCEL'}
`

func pickFolder(start, desc string) (string, bool, error) {
	u16 := utf16.Encode([]rune(pickScript))
	b := make([]byte, 0, len(u16)*2)
	for _, c := range u16 {
		b = append(b, byte(c), byte(c>>8))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, "powershell", "-NoProfile", "-STA", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", base64.StdEncoding.EncodeToString(b))
	c.Env = append(os.Environ(), "MV_START="+start, "MV_D="+desc)
	hideWindow(c)
	out, err := c.Output()
	if err != nil {
		return "", false, err
	}
	s := strings.TrimSpace(strings.TrimPrefix(string(out), "\ufeff"))
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	switch {
	case last == "CANCEL":
		return "", true, nil
	case strings.HasPrefix(last, "OK|") && len(last) > 3:
		return strings.TrimSpace(last[3:]), false, nil
	}
	return "", false, errors.New("hộp thoại chọn thư mục không trả kết quả")
}

// Tắt cả cây tiến trình của trình duyệt (Edge/Chrome còn nhiều tiến trình con giữ ống, làm Wait() treo).
func killTree(c *exec.Cmd) {
	if c == nil || c.Process == nil {
		return
	}
	k := exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(c.Process.Pid))
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	done := make(chan struct{})
	go func() { k.Run(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	c.Process.Kill()
}
