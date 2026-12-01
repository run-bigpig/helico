Unicode true
RequestExecutionLevel user
SetCompressor /SOLID lzma
SetDatablockOptimize on

!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "x64.nsh"
!include "FileFunc.nsh"

Name "Helico"
OutFile "${OUT_FILE}"
!ifdef TEST_INSTALLER
  InstallDir "$LOCALAPPDATA\Programs\helico-test-${APP_KEY}"
!else
  InstallDir "$LOCALAPPDATA\Programs\helico"
!endif
InstallDirRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "InstallLocation"
BrandingText "Helico"
ShowInstDetails show
ShowUninstDetails show

!define MUI_ABORTWARNING
!define MUI_ICON "helico.ico"
!define MUI_UNICON "helico.ico"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"
!insertmacro MUI_LANGUAGE "SimpChinese"

VIProductVersion "${NUMERIC_VERSION}"
VIAddVersionKey /LANG=1033 "ProductName" "Helico"
VIAddVersionKey /LANG=1033 "FileDescription" "helico Setup"
VIAddVersionKey /LANG=1033 "LegalCopyright" "helico contributors"
VIAddVersionKey /LANG=1033 "FileVersion" "${APP_VERSION}"
VIAddVersionKey /LANG=1033 "ProductVersion" "${APP_VERSION}"

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_OK|MB_ICONSTOP "This package requires 64-bit Windows."
    Abort
  ${EndIf}
  SetRegView 64
  SetShellVarContext current
  ReadRegStr $0 HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "InstallLocation"
  ${If} $0 != ""
    StrCpy $INSTDIR $0
  ${EndIf}
FunctionEnd

Section "helico" Main
  StrCpy $0 "$INSTDIR\versions\${PAYLOAD_ID}"
  StrCpy $2 0
findVersion:
  IfFileExists "$0\helico.exe" activate
  IfFileExists "$0\*.*" 0 stageVersion
  ; An uninstalled version can still contain a running daemon.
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

activate:
  SetOutPath "$INSTDIR"
  ClearErrors
  WriteUninstaller "$INSTDIR\Uninstall helico.exe"
  ${If} ${Errors}
    Abort "Unable to write the helico uninstaller."
  ${EndIf}
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "DisplayName" "Helico"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "DisplayVersion" "${APP_VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "DisplayIcon" "$0\helico.exe"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "UninstallString" '$\"$INSTDIR\Uninstall helico.exe$\"'
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "HelicoVersionDir" "$0"
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}" "NoRepair" 1
  !ifndef TEST_INSTALLER
    CreateShortcut "$SMPROGRAMS\helico.lnk" "$0\helico.exe" "--activate-installed-update"
    IfFileExists "$DESKTOP\helico.lnk" 0 +2
      CreateShortcut "$DESKTOP\helico.lnk" "$0\helico.exe" "--activate-installed-update"
  !endif
  ${GetParameters} $2
  ClearErrors
  ${GetOptions} "$2" "--helico-relaunch" $3
  IfErrors +2
    Exec '$\"$0\helico.exe$\" --activate-installed-update'
  Goto done

failed:
  SetOutPath "$INSTDIR"
  RMDir /r "$1"
  Abort "The helico release could not be staged. The previous version is still installed."
done:
SectionEnd

Function un.onInit
  SetRegView 64
  SetShellVarContext current
FunctionEnd

Section "Uninstall"
  !ifndef TEST_INSTALLER
    Delete "$SMPROGRAMS\helico.lnk"
  !endif
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP_KEY}"
  RMDir /r "$INSTDIR\versions"
  Delete "$INSTDIR\Uninstall helico.exe"
  RMDir "$INSTDIR"
SectionEnd
