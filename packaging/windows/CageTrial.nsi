Unicode true
RequestExecutionLevel user
!include "MUI2.nsh"
!include "x64.nsh"

Name "Cage P6 独立试用"
OutFile "${OUTPUT}"
InstallDir "$LOCALAPPDATA\Programs\Cage-P6\${BUILD}"
SetCompressor zlib
!define MUI_ICON "Cage.ico"
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"

Function .onInit
  SetRegView 64
  ReadRegStr $0 HKLM "SOFTWARE\Microsoft\Windows NT\CurrentVersion" "CurrentBuildNumber"
  ${IfNot} ${IsNativeAMD64}
  ${OrIf} $0 < 19045
    MessageBox MB_ICONSTOP "需要 Windows 10 22H2 或 Windows 11 的 x64 系统。" /SD IDOK
    SetErrorLevel 1633
    Quit
  ${EndIf}
FunctionEnd

Section
  ; Each build installs side by side. Never replace an existing application.
  IfFileExists "$INSTDIR\*.*" 0 +2
    Abort "安装目录已存在，请直接启动已安装的试用版。"
  SetOutPath "$INSTDIR"
  File "${APP}\Cage.exe" "${APP}\LICENSE" "${APP}\README.md" "${APP}\p6-migrate.ps1"
  File /r "${APP}\resources"
  SetRegView 32
  !define WEBVIEW "SOFTWARE\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"
  ReadRegStr $0 HKLM "${WEBVIEW}" "pv"
  ReadRegStr $1 HKCU "${WEBVIEW}" "pv"
  ${If} $0 == ""
  ${AndIf} $1 == ""
    ClearErrors
    ExecWait '"$INSTDIR\resources\runtime\MicrosoftEdgeWebView2RuntimeInstallerX64.exe" /silent /install' $0
    ${If} ${Errors}
    ${OrIf} $0 != 0
      Abort "请安装 Microsoft Edge WebView2 运行时后启动试用版。"
    ${EndIf}
  ${EndIf}
  IfSilent done
  CreateShortcut "$DESKTOP\Cage P6 独立试用.lnk" "$INSTDIR\Cage.exe"
  CreateShortcut "$SMPROGRAMS\Cage P6 独立试用.lnk" "$INSTDIR\Cage.exe"
  done:
SectionEnd
