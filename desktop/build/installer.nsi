Unicode true
RequestExecutionLevel user

!include "MUI2.nsh"

!ifndef OUTPUT_FILE
  !error "OUTPUT_FILE is required"
!endif
!ifndef APP_EXE
  !error "APP_EXE is required"
!endif
!ifndef NOTICES_FILE
  !error "NOTICES_FILE is required"
!endif
!ifndef ICON_FILE
  !error "ICON_FILE is required"
!endif
!ifndef APP_VERSION
  !error "APP_VERSION is required"
!endif

Name "Selfcloud Desktop"
OutFile "${OUTPUT_FILE}"
InstallDir "$LOCALAPPDATA\Selfcloud"
InstallDirRegKey HKCU "Software\Selfcloud\Desktop" "InstallDir"

!define MUI_ICON "${ICON_FILE}"
!define MUI_UNICON "${ICON_FILE}"
!define MUI_FINISHPAGE_TEXT "Mounting needs WinFsp."
!define MUI_FINISHPAGE_TEXT_LARGE
!define MUI_FINISHPAGE_LINK "Download WinFsp"
!define MUI_FINISHPAGE_LINK_LOCATION "https://winfsp.dev/rel/"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Section "Install"
  SetShellVarContext current
  SetOutPath "$INSTDIR"
  File "/oname=selfcloud-desktop.exe" "${APP_EXE}"
  File "${NOTICES_FILE}"
  WriteRegStr HKCU "Software\Selfcloud\Desktop" "InstallDir" "$INSTDIR"
  CreateDirectory "$SMPROGRAMS\Selfcloud"
  CreateShortcut "$SMPROGRAMS\Selfcloud\Selfcloud Desktop.lnk" "$INSTDIR\selfcloud-desktop.exe"
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop" "DisplayName" "Selfcloud Desktop"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop" "DisplayVersion" "${APP_VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop" "Publisher" "Selfcloud"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop" "DisplayIcon" "$INSTDIR\selfcloud-desktop.exe"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop" "InstallLocation" "$INSTDIR"
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop" "NoRepair" 1
SectionEnd

Section "Uninstall"
  SetShellVarContext current
  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "Selfcloud Desktop"
  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run" "Selfcloud Desktop"
  Delete "$INSTDIR\selfcloud-desktop.exe"
  Delete "$INSTDIR\THIRD_PARTY_NOTICES.md"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\Selfcloud\Selfcloud Desktop.lnk"
  RMDir "$SMPROGRAMS\Selfcloud"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Selfcloud Desktop"
  DeleteRegKey HKCU "Software\Selfcloud\Desktop"
SectionEnd
