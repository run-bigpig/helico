Unicode true
RequestExecutionLevel user
SetCompressor /SOLID lzma
SetDatablockOptimize on

!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "x64.nsh"
!include "FileFunc.nsh"
!include "nsDialogs.nsh"

!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}"

Var InstalledDirectory
Var MaintenanceAction
Var UninstallOption
Var SetupMutex
Var LaunchTarget

Name "Helico"
OutFile "${OUT_FILE}"
!ifdef TEST_INSTALLER
  InstallDir "$LOCALAPPDATA\Programs\helico-test-${APP_KEY}"
!else
  InstallDir "$LOCALAPPDATA\Programs\helico"
!endif
InstallDirRegKey HKCU "${UNINSTALL_KEY}" "InstallLocation"
BrandingText "Helico"
ShowInstDetails show
ShowUninstDetails show

!define MUI_ABORTWARNING
!define MUI_ICON "helico.ico"
!define MUI_UNICON "helico.ico"
!define MUI_PAGE_CUSTOMFUNCTION_PRE SkipForExistingInstallation
!insertmacro MUI_PAGE_WELCOME
Page custom MaintenancePage MaintenancePageLeave
!define MUI_PAGE_CUSTOMFUNCTION_PRE SkipForExistingInstallation
!define MUI_PAGE_CUSTOMFUNCTION_LEAVE CheckNewInstallDirectory
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_RUN
!define MUI_FINISHPAGE_RUN_FUNCTION LaunchInstalledDesktop
!define MUI_FINISHPAGE_RUN_TEXT "$(LaunchHelico)"
!define MUI_FINISHPAGE_RUN_NOTCHECKED
!define MUI_PAGE_CUSTOMFUNCTION_SHOW ConfigureFinishPage
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"
!insertmacro MUI_LANGUAGE "SimpChinese"

LangString CloseDesktopsFailed ${LANG_ENGLISH} "Setup could not close the running Helico desktop."
LangString CloseDesktopsFailed ${LANG_SIMPCHINESE} "安装程序未能关闭正在运行的袖蝶桌面。"
LangString MaintenanceTitle ${LANG_ENGLISH} "Helico is already installed"
LangString MaintenanceTitle ${LANG_SIMPCHINESE} "已安装袖蝶"
LangString MaintenanceSubtitle ${LANG_ENGLISH} "Choose an action for this installation."
LangString MaintenanceSubtitle ${LANG_SIMPCHINESE} "请选择要执行的操作。"
LangString RepairChoice ${LANG_ENGLISH} "Repair — replace the program files with those in this installer"
LangString RepairChoice ${LANG_SIMPCHINESE} "修复：使用此安装包替换程序文件"
LangString UninstallChoice ${LANG_ENGLISH} "Uninstall — empty the installation folder"
LangString UninstallChoice ${LANG_SIMPCHINESE} "卸载：清空安装目录中的内容"
LangString DirectoryRequired ${LANG_ENGLISH} "Choose a new or empty directory for Helico."
LangString DirectoryRequired ${LANG_SIMPCHINESE} "请选择一个新建目录或空目录安装袖蝶。"
LangString RemoveFailed ${LANG_ENGLISH} "Setup could not empty the Helico installation folder."
LangString RemoveFailed ${LANG_SIMPCHINESE} "安装程序未能清空袖蝶安装目录。"
LangString SetupBusy ${LANG_ENGLISH} "Another Helico installer or uninstaller is already running."
LangString SetupBusy ${LANG_SIMPCHINESE} "另一个袖蝶安装程序或卸载程序正在运行。"
LangString LaunchHelico ${LANG_ENGLISH} "Launch Helico"
LangString LaunchHelico ${LANG_SIMPCHINESE} "启动袖蝶"

VIProductVersion "${NUMERIC_VERSION}"
VIAddVersionKey /LANG=1033 "ProductName" "Helico"
VIAddVersionKey /LANG=1033 "FileDescription" "helico Setup"
VIAddVersionKey /LANG=1033 "LegalCopyright" "helico contributors"
VIAddVersionKey /LANG=1033 "FileVersion" "${APP_VERSION}"
VIAddVersionKey /LANG=1033 "ProductVersion" "${APP_VERSION}"

!macro AcquireSetupMutex
  System::Call 'kernel32::CreateMutexW(p 0, i 0, w "Local\Helico.Setup.${APP_KEY}") p .r0 ?e'
  Pop $1
  StrCpy $SetupMutex $0
  ${If} $SetupMutex == 0
  ${OrIf} $1 == 183
    MessageBox MB_OK|MB_ICONEXCLAMATION "$(SetupBusy)" /SD IDOK
    SetErrorLevel 1
    Abort
  ${EndIf}
!macroend

!macro ExtractSetupHelper
  InitPluginsDir
  ClearErrors
  File "/oname=$PLUGINSDIR\helico-close.exe" "${CLOSE_DESKTOPS}"
  IfErrors 0 +3
    SetErrorLevel 1
    Abort "Unable to extract the Helico setup helper."
!macroend

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_OK|MB_ICONSTOP "This package requires 64-bit Windows."
    Abort
  ${EndIf}
  SetRegView 64
  SetShellVarContext current
  !insertmacro AcquireSetupMutex
  !insertmacro ExtractSetupHelper
  ReadRegStr $InstalledDirectory HKCU "${UNINSTALL_KEY}" "InstallLocation"
  StrCpy $MaintenanceAction "repair"
  ${If} $InstalledDirectory != ""
    StrCpy $INSTDIR $InstalledDirectory
    Call CloseRunningDesktops
  ${EndIf}
FunctionEnd

Function MaintenancePage
  ${If} $InstalledDirectory == ""
    Abort
  ${EndIf}
  !insertmacro MUI_HEADER_TEXT "$(MaintenanceTitle)" "$(MaintenanceSubtitle)"
  nsDialogs::Create 1018
  Pop $0
  ${If} $0 == "error"
    SetErrorLevel 1
    Quit
  ${EndIf}
  ${NSD_CreateLabel} 0 0 100% 25u "$INSTDIR"
  Pop $0
  ${NSD_CreateFirstRadioButton} 0 30u 100% 18u "$(RepairChoice)"
  Pop $0
  ${NSD_CreateAdditionalRadioButton} 0 53u 100% 18u "$(UninstallChoice)"
  Pop $UninstallOption
  ${If} $MaintenanceAction == "uninstall"
    ${NSD_Check} $UninstallOption
  ${Else}
    ${NSD_Check} $0
  ${EndIf}
  nsDialogs::Show
FunctionEnd

Function MaintenancePageLeave
  ${NSD_GetState} $UninstallOption $0
  StrCpy $MaintenanceAction "repair"
  ${If} $0 == ${BST_CHECKED}
    StrCpy $MaintenanceAction "uninstall"
  ${EndIf}
FunctionEnd

Function SkipForExistingInstallation
  ${If} $InstalledDirectory != ""
    Abort
  ${EndIf}
FunctionEnd

Function ConfigureFinishPage
  ${If} $LaunchTarget == ""
    ShowWindow $mui.FinishPage.Run ${SW_HIDE}
  ${EndIf}
FunctionEnd

Function LaunchInstalledDesktop
  ${If} $LaunchTarget != ""
    Exec '$\"$LaunchTarget$\" --activate-installed-update'
    StrCpy $LaunchTarget ""
  ${EndIf}
FunctionEnd

!macro CheckNewDirectory Options ErrorLevel
  nsExec::ExecToStack '"$PLUGINSDIR\helico-close.exe" --check-install-directory "$INSTDIR\." ${Options}'
  Pop $3
  Pop $4
  ${If} $3 != "0"
    DetailPrint "$4"
    MessageBox MB_OK|MB_ICONEXCLAMATION "$(DirectoryRequired)" /SD IDOK
    !if ${ErrorLevel} != 0
      SetErrorLevel ${ErrorLevel}
    !endif
    Abort
  ${EndIf}
!macroend

Function CheckNewInstallDirectory
  !insertmacro CheckNewDirectory "" 0
FunctionEnd

Function CloseRunningDesktops
  !ifdef TEST_INSTALLER
    nsExec::ExecToStack '"$PLUGINSDIR\helico-close.exe" --directory "$INSTDIR\versions"'
  !else
    nsExec::ExecToStack '"$PLUGINSDIR\helico-close.exe"'
  !endif
  Pop $3
  Pop $4
  ${If} $3 != "0"
    DetailPrint "$(CloseDesktopsFailed)"
    DetailPrint "$4"
    MessageBox MB_OK|MB_ICONEXCLAMATION "$(CloseDesktopsFailed)$\r$\n$4" /SD IDOK
    SetErrorLevel 1
    Abort
  ${EndIf}
FunctionEnd

!macro RemoveInstallation
  ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "InstallLocation"
  ReadRegStr $1 HKCU "${UNINSTALL_KEY}" "HelicoVersionDir"
  ${If} $0 == ""
  ${OrIf} $0 != $INSTDIR
  ${OrIf} $1 == ""
    SetErrorLevel 1
    Abort "$(RemoveFailed)"
  ${EndIf}
  ; The uninstaller runs from a temporary copy. Keep its working directory outside the install.
  SetOutPath "$TEMP"
  nsExec::ExecToStack '"$PLUGINSDIR\helico-close.exe" --remove-installation "$INSTDIR\." --active-version "$1\."'
  Pop $3
  Pop $4
  ${If} $3 != "0"
    DetailPrint "$4"
    SetErrorLevel 1
    Abort "$(RemoveFailed)"
  ${EndIf}
  !ifndef TEST_INSTALLER
    Delete "$SMPROGRAMS\helico.lnk"
    Delete "$DESKTOP\helico.lnk"
  !endif
  DeleteRegKey HKCU "${UNINSTALL_KEY}"
!macroend

Section "helico" Main
  Call CloseRunningDesktops
  ${If} $MaintenanceAction == "uninstall"
    !insertmacro RemoveInstallation
    Goto done
  ${EndIf}
  ${If} $InstalledDirectory == ""
    !insertmacro CheckNewDirectory "--prepare" 1
  ${EndIf}
  StrCpy $0 "$INSTDIR\versions\${PAYLOAD_ID}"
  StrCpy $2 0
findVersion:
  IfFileExists "$0\*.*" 0 stageVersion
  ; Repair always stages a full new payload, even when the fingerprint matches.
  IntOp $2 $2 + 1
  StrCpy $0 "$INSTDIR\versions\${PAYLOAD_ID}-$2"
  Goto findVersion

stageVersion:
  ; Keep the extraction path short enough for npm's deepest filenames.
  StrCpy $1 "$INSTDIR\versions\.${PAYLOAD_FINGERPRINT}"
  RMDir /r "$1"
  ClearErrors
  SetOutPath "$1"
  File /r "${PAYLOAD_DIR}/*"
  IfErrors failed
  SetOutPath "$INSTDIR"
  ClearErrors
  Rename "$1" "$0"
  IfErrors failed

  Call CloseRunningDesktops
  SetOutPath "$INSTDIR"
  ClearErrors
  WriteUninstaller "$INSTDIR\Uninstall helico.exe"
  ${If} ${Errors}
    Abort "Unable to write the helico uninstaller."
  ${EndIf}
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayName" "Helico"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayVersion" "${APP_VERSION}"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayIcon" "$0\helico.exe"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "UninstallString" '$\"$INSTDIR\Uninstall helico.exe$\"'
  WriteRegStr HKCU "${UNINSTALL_KEY}" "HelicoVersionDir" "$0"
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoRepair" 1
  !ifndef TEST_INSTALLER
    CreateShortcut "$SMPROGRAMS\helico.lnk" "$0\helico.exe" "--activate-installed-update"
    IfFileExists "$DESKTOP\helico.lnk" 0 +2
      CreateShortcut "$DESKTOP\helico.lnk" "$0\helico.exe" "--activate-installed-update"
  !endif
  !ifdef TEST_INSTALLER
    StrCpy $5 "--image-copy-only"
  !else
    StrCpy $5 ""
  !endif
  nsExec::ExecToStack '"$PLUGINSDIR\helico-close.exe" --register-image-cli "$INSTDIR\." --active-version "$0\." $5'
  Pop $3
  Pop $4
  ${If} $3 != "0"
    DetailPrint "$4"
  ${EndIf}
  StrCpy $LaunchTarget "$0\helico.exe"
  ${GetParameters} $2
  ClearErrors
  ${GetOptions} "$2" "--helico-relaunch" $3
  IfErrors +2
    Call LaunchInstalledDesktop
  Goto done

failed:
  SetErrorLevel 1
  SetOutPath "$INSTDIR"
  RMDir /r "$1"
  Abort "The helico release could not be staged. The previous version is still installed."
done:
SectionEnd

Function un.onInit
  SetRegView 64
  SetShellVarContext current
  !insertmacro AcquireSetupMutex
  !insertmacro ExtractSetupHelper
FunctionEnd

Section "Uninstall"
  !insertmacro RemoveInstallation
SectionEnd
