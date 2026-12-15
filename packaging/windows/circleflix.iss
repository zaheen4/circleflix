; CircleFlix Inno Setup installer.
;
; Build inputs (produced before compiling):
;   - dist\CircleFlix\             PyInstaller onedir output (circleflix.spec)
;   - packaging\staging\mpv\       bundled mpv runtime files (download_components.py)
;   - packaging\staging\ffmpeg\    bundled ffmpeg/ffprobe binaries (download_components.py)
;   - packaging\staging\licenses\  third-party license texts + NOTICE.txt
; Compile with ISCC.exe (Windows CI job). This script has been compiled
; and silent-installed end-to-end (ISCC 6.7.4 under Wine, plus the
; Windows CI release smoke); Pascal details flagged below remain
; compile-reviewed where Wine/CI cannot exercise interactive pages.

#define AppVersion "0.2.0"
; AppVersion must be bumped together with pyproject.toml [project] version,
; then packaging/windows/version_info.txt regenerated via packaging/make_icon.py.

[Setup]
; AppId provenance: generated once with python uuid.uuid4() (2026-12-13).
; Never change it — Windows uses it to recognise upgrades of this app.
AppId={{4E5B6F77-E334-4421-8BF1-7431518C5637}
AppName=CircleFlix
AppVersion={#AppVersion}
AppPublisher=CircleFlix
MinVersion=10.0
DefaultDirName={localappdata}\Programs\CircleFlix
DefaultGroupName=CircleFlix
PrivilegesRequired=lowest
OutputDir=..\..\dist
OutputBaseFilename=CircleFlix-Setup-{#AppVersion}
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
LicenseFile=..\..\LICENSE
SetupIconFile=..\assets\circleflix.ico
UninstallDisplayIcon={app}\CircleFlix.exe

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Types]
; A custom type must exist or Setup ignores /COMPONENTS in silent
; installs (only the specified components would never be selected).
; The optional components below belong to no type, so they start
; unchecked under the custom type. Do not add Check: functions
; returning False to them: that makes them unselectable via
; /COMPONENTS in silent installs (verified by SAVEINF output).
Name: "custom"; Description: "Custom installation"; Flags: iscustom

[Components]
Name: "mpv"; Description: "Bundled mpv player (~35 MB download): tracked playback with resume via the mpv IPC pipe. Leave unchecked to use your own installed VLC/mpv/MPC instead."; Types:
Name: "ffmpeg"; Description: "Bundled FFmpeg tools (~120 MB download): enables the built-in browser player (file probing and remuxing). Leave unchecked if you only use external players or already have ffmpeg installed."; Types:

[Tasks]
Name: "autostart"; Description: "Start CircleFlix at sign-in (background tray)"; GroupDescription: "Additional shortcuts:"
Name: "desktopicon"; Description: "Create a desktop shortcut"; GroupDescription: "Additional shortcuts:"

[Files]
; PyInstaller onedir payload (exe + _internal + licenses datas + aria2c sibling).
Source: "..\..\dist\CircleFlix\*"; DestDir: "{app}"; Flags: ignoreversion recursesubdirs createallsubdirs
; Optional bundled mpv: sibling mpv\ directory beside the exe (the exact
; layout player discovery probes when frozen). Not part of the PyInstaller
; build; copied here only when the component is selected.
Source: "..\..\packaging\staging\mpv\*"; DestDir: "{app}\mpv"; Components: mpv; Flags: ignoreversion recursesubdirs createallsubdirs
; Optional bundled ffmpeg/ffprobe: sibling ffmpeg\ directory beside the
; exe (the layout built-in player tool resolution probes when frozen).
Source: "..\..\packaging\staging\ffmpeg\*"; DestDir: "{app}\ffmpeg"; Components: ffmpeg; Flags: ignoreversion recursesubdirs createallsubdirs
; Third-party license texts (also inside the onedir _internal\licenses datas).
Source: "..\..\packaging\staging\licenses\*"; DestDir: "{app}\licenses"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{userprograms}\CircleFlix\CircleFlix"; Filename: "{app}\CircleFlix.exe"; Comment: "CircleFlix media library"
Name: "{autodesktop}\CircleFlix"; Filename: "{app}\CircleFlix.exe"; Tasks: desktopicon; Comment: "CircleFlix media library"

[Run]
Filename: "{app}\CircleFlix.exe"; Description: "Launch CircleFlix"; Flags: nowait postinstall skipifsilent

[Code]
var
  LibPage: TInputDirWizardPage;
  LibFreeLabel: TLabel;
  DescMemo: TNewMemo;
  WipeData: Boolean;

function SilentMode(): Boolean;
var
  I: Integer;
  P: String;
begin
  { WizardSilent cannot be called during Uninstall; scan the command
    line instead (valid in both Setup and the Uninstaller). }
  Result := False;
  for I := 1 to ParamCount do
  begin
    P := Uppercase(ParamStr(I));
    if (P = '/VERYSILENT') or (P = '/SILENT') then
      Result := True;
  end;
end;

procedure ComponentsListClick(Sender: TObject);
begin
  { Show only the selected component description. ItemIndex follows
    component definition order: 0 = mpv, 1 = ffmpeg. }
  if WizardForm.ComponentsList.ItemIndex = 0 then
    DescMemo.Text := 'Bundled mpv player (~35 MB download): tracked playback with resume via the mpv IPC pipe. Leave unchecked to use your own installed VLC/mpv/MPC instead.';
  if WizardForm.ComponentsList.ItemIndex = 1 then
    DescMemo.Text := 'Bundled FFmpeg tools (~120 MB download): enables the built-in browser player (file probing and remuxing). Leave unchecked if you only use external players or already have ffmpeg installed.';
end;

procedure UpdateLibraryFreeSpace(Sender: TWizardPage);
var
  DirPath: String;
  RootPath: String;
  FreeSpace: Int64;
  TotalSpace: Int64;
begin
  DirPath := LibPage.Values[0];
  RootPath := ExtractFileDrive(DirPath);
  if RootPath = '' then
    RootPath := DirPath;
  if Copy(RootPath, Length(RootPath), 1) <> '\' then
    RootPath := RootPath + '\';
  if GetSpaceOnDisk64(RootPath, FreeSpace, TotalSpace) then
    LibFreeLabel.Caption := IntToStr(FreeSpace div 1048576) + ' MB free on this drive'
  else
    LibFreeLabel.Caption := '';
end;

function DefaultLibraryDir(): String;
begin
  { Inno has no user-profile constant, and the Shell Folders
    registry value comes back unexpanded (%USERPROFILE%\...),
    which the wizard page validation rejects. %APPDATA% sits at
    <profile>\AppData\Roaming, so the profile is two levels up. }
  Result := ExtractFileDir(ExtractFileDir(
      ExpandConstant('{userappdata}'))) + '\Videos\CircleLibrary';
  Log('DefaultLibraryDir = ' + Result);
end;

procedure InitializeWizard;
begin
  { Description pane under the components list (optional components). }
  if WizardForm.ComponentsList <> nil then
  begin
    WizardForm.ComponentsList.OnClick := @ComponentsListClick;
    WizardForm.ComponentsList.Height := WizardForm.ComponentsList.Height - 72;
    DescMemo := TNewMemo.Create(WizardForm);
    DescMemo.Parent := WizardForm.ComponentsList.Parent;
    DescMemo.Left := WizardForm.ComponentsList.Left;
    DescMemo.Top := WizardForm.ComponentsList.Top + WizardForm.ComponentsList.Height + 8;
    DescMemo.Width := WizardForm.ComponentsList.Width;
    DescMemo.Height := 64;
    DescMemo.ReadOnly := True;
    DescMemo.Text := 'Bundled mpv player (~35 MB download): tracked playback with resume via the mpv IPC pipe. Leave unchecked to use your own installed VLC/mpv/MPC instead.';
  end;

  { Library folder page: defaults to the user's Videos folder (the same
    Path.home()/Videos default the app itself uses). The choice is consumed
    in CurStepChanged (ssPostInstall): a config .env is seeded with
    CIRCLEFLIX_LIBRARY=<choice> only when no existing choice is present
    (no .env, and settings.json has no library key); silent installs keep
    the default. }
  LibPage := CreateInputDirPage(
    wpSelectDir,
    'Library folder',
    'Where should CircleFlix store downloaded media?',
    'Choose the folder for downloaded series and movies.',
    False, '');
  LibPage.Add('Library folder:');
  LibPage.Values[0] := DefaultLibraryDir();
  LibFreeLabel := TLabel.Create(LibPage);
  LibFreeLabel.Parent := LibPage.Surface;
  LibFreeLabel.Left := LibPage.Edits[0].Left;
  LibFreeLabel.Top := LibPage.Edits[0].Top + LibPage.Edits[0].Height + 10;
  LibPage.OnActivate := @UpdateLibraryFreeSpace;
end;

procedure CloseRunningCircleFlix;
var
  ResultCode: Integer;
  Lines: TArrayOfString;
  I: Integer;
  J: Integer;
  Found: Boolean;
  ProbeFile: String;
begin
  { Graceful first: taskkill without /F sends WM_CLOSE to the windowed tray
    exe. Poll briefly via tasklist, then force with the process tree (/T,
    so a spawned aria2c child is taken down with it). The app keeps no
    unsaved in-memory state; its database is WAL-backed SQLite. }
  Exec('taskkill.exe', '/IM CircleFlix.exe /T', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  ProbeFile := ExpandConstant('{tmp}\circleflix-procs.txt');
  Found := False;
  for I := 1 to 20 do
  begin
    DeleteFile(ProbeFile);
    Exec('cmd.exe', '/c tasklist /FI "IMAGENAME eq CircleFlix.exe" /NH > "' + ProbeFile + '"', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
    Found := False;
    if LoadStringsFromFile(ProbeFile, Lines) then
      for J := Low(Lines) to High(Lines) do
        if Pos('CircleFlix.exe', Lines[J]) > 0 then
          Found := True;
    if not Found then
      break;
  end;
  if Found then
    Exec('taskkill.exe', '/IM CircleFlix.exe /T /F', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  { Upgrade path: close a running tray instance from the install dir
    before files are overwritten. Returning '' lets setup proceed. }
  CloseRunningCircleFlix;
  Result := '';
end;

procedure RegisterAutostartTask;
var
  ResultCode: Integer;
  Target: String;
  Created: Boolean;
begin
  if not WizardIsTaskSelected('autostart') then
    exit;
  Target := '"' + ExpandConstant('{app}\CircleFlix.exe') + ' --background"';
  { Windowed exe: the on-logon task shows no console flash. }
  Created := Exec('schtasks.exe', '/Create /F /SC ONLOGON /TN CircleFlix /TR ' + Target + ' /RL LIMITED', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  if (not Created) or (ResultCode <> 0) then
  begin
    Log('schtasks create failed, result code ' + IntToStr(ResultCode));
    if not SilentMode() then
      MsgBox('CircleFlix could not register the sign-in task. You can still start it yourself from the Start menu.', mbInformation, MB_OK);
  end;
end;

function DeleteAutostartTask(): Boolean;
var
  ResultCode: Integer;
  Ran: Boolean;
begin
  Result := True;
  { Query first so deleting an absent task is a silent success (fresh
    installs that never selected autostart), not a spurious failure. }
  Ran := Exec('schtasks.exe', '/Query /TN CircleFlix', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  if (not Ran) or (ResultCode <> 0) then
    exit;
  Ran := Exec('schtasks.exe', '/Delete /F /TN CircleFlix', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  if (not Ran) or (ResultCode <> 0) then
  begin
    Result := False;
    Log('schtasks delete failed, result code ' + IntToStr(ResultCode));
    if not SilentMode() then
      MsgBox('CircleFlix could not remove its sign-in task. You can remove it manually with Task Scheduler (task name: CircleFlix).', mbInformation, MB_OK);
  end;
end;

function SettingsJsonHasLibraryKey(ConfigDir: String): Boolean;
var
  Lines: TArrayOfString;
  I: Integer;
begin
  { True when an existing choice is already persisted in settings.json
    (the in-app settings surface writes CIRCLEFLIX_LIBRARY there). }
  Result := False;
  if LoadStringsFromFile(ConfigDir + '\settings.json', Lines) then
    for I := Low(Lines) to High(Lines) do
      if Pos('"CIRCLEFLIX_LIBRARY"', Lines[I]) > 0 then
        Result := True;
end;

procedure WriteLibraryEnv;
var
  ConfigDir: String;
  EnvPath: String;
begin
  { Seed CIRCLEFLIX_LIBRARY into the config .env only when the user has
    no existing choice: no config .env yet AND settings.json carries no
    library key. The .env layer outranks settings.json, so seeding over
    an existing in-app choice on upgrade would silently revert it.
    Existing .env/settings.json are authoritative and never overwritten. }
  ConfigDir := ExpandConstant('{userappdata}\CircleFlix');
  EnvPath := ConfigDir + '\.env';
  if FileExists(EnvPath) then
    exit;
  if SettingsJsonHasLibraryKey(ConfigDir) then
    exit;
  ForceDirectories(ConfigDir);
  SaveStringToFile(EnvPath, 'CIRCLEFLIX_LIBRARY=' + LibPage.Values[0] + #13#10, False);
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
  begin
    WriteLibraryEnv;
    if WizardIsTaskSelected('autostart') then
      RegisterAutostartTask
    else
      { Unchecked on upgrade: remove a task an earlier install registered. }
      DeleteAutostartTask;
  end;
end;

function InitializeUninstall(): Boolean;
begin
  Result := True;
  { Wipe opt-in: preservation is the default uninstall behaviour and
    the only silent path. Interactive uninstalls ask explicitly with
    No focused. (CreateInputOptionPage cannot be called during
    uninstall — Inno raises a fatal runtime error — so a confirmation
    prompt is the supported mechanism here.) }
  WipeData := False;
  if not SilentMode() then
    WipeData :=
      MsgBox(
        'Uninstall CircleFlix?' + #10#10 +
        'By default your library, settings, and database are kept.' + #10 +
        'Delete them permanently as well? This cannot be undone.',
        mbConfirmation, MB_YESNO or MB_DEFBUTTON2) = IDYES;
end;

function LibraryPathFromEnv(ConfigDir: String): String;
var
  Lines: TArrayOfString;
  I: Integer;
  EnvFile: String;
begin
  Result := DefaultLibraryDir();
  EnvFile := ConfigDir + '\.env';
  if LoadStringsFromFile(EnvFile, Lines) then
    for I := Low(Lines) to High(Lines) do
      if Copy(Lines[I], 1, 19) = 'CIRCLEFLIX_LIBRARY=' then
        Result := Copy(Lines[I], 20, Length(Lines[I]));
end;

procedure DeleteTreeByCmd(DirPath: String);
var
  ResultCode: Integer;
begin
  if DirPath <> '' then
    Exec('cmd.exe', '/c rd /s /q "' + DirPath + '"', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  ConfigDir: String;
  StateDir: String;
begin
  if CurUninstallStep = usUninstall then
  begin
    CloseRunningCircleFlix;
    DeleteAutostartTask;
    { Shortcuts in the user programs and desktop folders are removed by
      the uninstaller itself for entries declared in [Icons]. }
    if WipeData then
    begin
      ConfigDir := ExpandConstant('{userappdata}\CircleFlix');
      StateDir := ExpandConstant('{localappdata}\CircleFlix');
      DeleteTreeByCmd(StateDir);
      DeleteTreeByCmd(LibraryPathFromEnv(ConfigDir));
      DeleteTreeByCmd(ConfigDir);
    end;
  end;
end;
