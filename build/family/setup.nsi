Unicode true
RequestExecutionLevel user
!include "MUI2.nsh"
!include "x64.nsh"
!define PRODUCT "Magpie Plus Family"
!define UNKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\MagpiePlusFamily"
!define OUTPUT "..\..\release\family-rc4"
!define RUNKEY "Software\Microsoft\Windows\CurrentVersion\Run"
Name "${PRODUCT} RC4"
OutFile "${OUTPUT}\Magpie-Plus-Family-Setup-x64-RC4.exe"
InstallDir "$LOCALAPPDATA\Programs\MagpiePlusFamily"
SetCompressor /SOLID zlib
VIProductVersion "0.1.5322.4"
VIAddVersionKey "ProductName" "${PRODUCT}"
VIAddVersionKey "FileDescription" "${PRODUCT} RC4 Setup"
VIAddVersionKey "FileVersion" "0.1.5322.4"
VIAddVersionKey "LegalCopyright" "See LICENSE"
!define MUI_ICON "..\..\internal\gui\icon-windows.ico"
!define MUI_ABORTWARNING
!define MUI_WELCOMEPAGE_TITLE "安装 Magpie Plus Family RC4"
!define MUI_WELCOMEPAGE_TEXT "管理员和成员使用同一程序。家庭统计默认关闭，加入时需要邀请码。$\r$\n$\r$\n安装位置为 $INSTDIR。已有 Magpie 版本共用个人配置，请先退出旧版及托盘进程。$\r$\n$\r$\n本次安装只对当前 Windows 用户生效。"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TEXT "请先在 AGY 登录家庭账号，再粘贴管理员给你的完整邀请。$\r$\n$\r$\n你可以选择读取哪些本机会话、是否随 Windows 在托盘启动。安装本身不会开启上报。"
!define MUI_FINISHPAGE_RUN "$INSTDIR\magpie.exe"
!define MUI_FINISHPAGE_RUN_PARAMETERS "gui family-setup"
!define MUI_FINISHPAGE_RUN_TEXT "打开 Magpie，设置家庭组用量统计"
!define MUI_FINISHPAGE_SHOWREADME "$INSTDIR\使用说明.txt"
!define MUI_FINISHPAGE_SHOWREADME_NOTCHECKED
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"

Function .onInit
    ${IfNot} ${RunningX64}
        MessageBox MB_ICONSTOP "需要 64 位 Windows。" /SD IDOK
        Abort
    ${EndIf}
    StrCpy $INSTDIR "$LOCALAPPDATA\Programs\MagpiePlusFamily"
    SetRegView 64
FunctionEnd

Section
    SetOutPath "$INSTDIR"
    File "${OUTPUT}\customer\magpie.exe"
    File "..\..\LICENSE"
    File "..\..\THIRD_PARTY_NOTICES"
    File "使用说明.txt"
    WriteUninstaller "$INSTDIR\Uninstall.exe"
    CreateShortcut "$SMPROGRAMS\${PRODUCT}.lnk" "$INSTDIR\magpie.exe" "gui family-setup"
    WriteRegStr HKCU "${UNKEY}" "DisplayName" "${PRODUCT}"
    WriteRegStr HKCU "${UNKEY}" "DisplayVersion" "0.1.5322-plus.family.rc4"
    WriteRegStr HKCU "${UNKEY}" "DisplayIcon" "$INSTDIR\magpie.exe"
    WriteRegStr HKCU "${UNKEY}" "InstallLocation" "$INSTDIR"
    WriteRegStr HKCU "${UNKEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
    WriteRegDWORD HKCU "${UNKEY}" "NoModify" 1
    WriteRegDWORD HKCU "${UNKEY}" "NoRepair" 1
SectionEnd

Section "Uninstall"
    SetRegView 64
    Delete "$INSTDIR\magpie.exe"
    IfFileExists "$INSTDIR\magpie.exe" 0 proceed
    MessageBox MB_ICONSTOP "请退出 Magpie 及托盘进程后重试。" /SD IDOK
    Abort
    proceed:
    ReadRegStr $0 HKCU "${RUNKEY}" "magpie"
    ${If} $0 == '"$INSTDIR\magpie.exe" tray'
        DeleteRegValue HKCU "${RUNKEY}" "magpie"
    ${EndIf}
    Delete "$INSTDIR\使用说明.txt"
    Delete "$INSTDIR\LICENSE"
    Delete "$INSTDIR\THIRD_PARTY_NOTICES"
    Delete "$SMPROGRAMS\${PRODUCT}.lnk"
    DeleteRegKey HKCU "${UNKEY}"
    Delete "$INSTDIR\Uninstall.exe"
    RMDir "$INSTDIR"
SectionEnd
