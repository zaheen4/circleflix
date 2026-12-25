; CircleFlix Inno Setup installer.
;
; Build inputs (produced before compiling):
;   - dist\CircleFlix.exe          Go binary (frontend + tray icon embedded)
;   - packaging\staging\aria2c\    aria2c.exe download engine
;   - packaging\staging\mpv\       bundled mpv runtime files (fetch-components)
;   - packaging\staging\ffmpeg\    bundled ffmpeg/ffprobe binaries (fetch-components)
;   - packaging\staging\licenses\  third-party license texts + NOTICE.txt
; Compile with ISCC.exe (Windows CI job). This script has been compiled
; and silent-installed end-to-end (ISCC 6.7.4 under Wine, plus the
; Windows CI release smoke); Pascal details flagged below remain
; compile-reviewed where Wine/CI cannot exercise interactive pages.
;
; The installer never writes CircleFlix config files itself. The library
; choice is persisted by the app's own CLI:
;   CircleFlix.exe configure --library <path>
; which sets library_path in config.json while preserving every other
; value (and is skipped when config.json already exists, so an in-app
; choice survives upgrades).

#ifndef AppVersion
#define AppVersion "0.6.1"
#endif
; Default for local compiles. Release CI passes /DAppVersion=<tag>
; so the installer version always matches the binary it packages.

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
UninstallDisplayIcon={app}\circleflix.ico

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Types]
; A custom type must exist or Setup ignores /COMPONENTS in silent
; installs (only the specified components would never be selected).
; The optional components below belong to the custom type so they
; start checked (bundled players/tools are the recommended setup);
; users can still uncheck them here, and /COMPONENTS overrides in
; silent installs. Do not add Check: functions returning False to
; them: that makes them unselectable via /COMPONENTS in silent
; installs (verified by SAVEINF output).
Name: "custom"; Description: "Custom installation"; Flags: iscustom

[Components]
Name: "mpv"; Description: "Bundled mpv player (~35 MB download): tracked playback with resume via the mpv IPC pipe. Leave unchecked to use your own installed VLC/mpv instead."; Types: custom
Name: "ffmpeg"; Description: "Bundled FFmpeg tools (~120 MB download): enables the built-in browser player (file probing and remuxing). Leave unchecked if you only use external players or already have ffmpeg installed."; Types: custom

[Tasks]
Name: "autostart"; Description: "Start CircleFlix at sign-in (background tray)"; GroupDescription: "Additional shortcuts:"
Name: "desktopicon"; Description: "Create a desktop shortcut"; GroupDescription: "Additional shortcuts:"
Name: "addtopath"; Description: "Add CircleFlix to my PATH so 'circleflix' works in new terminals (the current PATH is backed up next to the app first)"; GroupDescription: "Command line:"

[Files]
; Go binary: server, web UI, tray, and CLI in one executable.
Source: "..\..\dist\CircleFlix.exe"; DestDir: "{app}"; Flags: ignoreversion
; Shortcut/uninstaller icon (the exe also embeds this icon and its
; version resources via packaging/build-go.sh).
Source: "..\assets\circleflix.ico"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\assets\circleflix.png"; DestDir: "{app}"; Flags: ignoreversion
; Download engine beside the exe (discovery and the worker spawn it from
; the exe directory).
Source: "..\..\packaging\staging\aria2c\aria2c.exe"; DestDir: "{app}"; Flags: ignoreversion
; Optional bundled mpv: sibling mpv\ directory beside the exe (the exact
; layout player discovery probes). Not part of the Go build; copied here
; only when the component is selected.
Source: "..\..\packaging\staging\mpv\*"; DestDir: "{app}\mpv"; Components: mpv; Flags: ignoreversion recursesubdirs createallsubdirs
; Optional bundled ffmpeg/ffprobe: sibling ffmpeg\ directory beside the
; exe (the layout built-in player tool resolution probes).
Source: "..\..\packaging\staging\ffmpeg\*"; DestDir: "{app}\ffmpeg"; Components: ffmpeg; Flags: ignoreversion recursesubdirs createallsubdirs
; Third-party license texts for the bundled components.
Source: "..\..\packaging\staging\licenses\*"; DestDir: "{app}\licenses"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{userprograms}\CircleFlix\CircleFlix"; Filename: "{app}\CircleFlix.exe"; IconFilename: "{app}\circleflix.ico"; Comment: "CircleFlix media library"
Name: "{autodesktop}\CircleFlix"; Filename: "{app}\CircleFlix.exe"; IconFilename: "{app}\circleflix.ico"; Tasks: desktopicon; Comment: "CircleFlix media library"

[Run]
Filename: "{app}\CircleFlix.exe"; Description: "Launch CircleFlix"; Flags: nowait postinstall skipifsilent

[Code]
var
  LibPage: TInputDirWizardPage;
  LibFreeLabel: TLabel;
  DescMemo: TNewMemo;
  WipeData: Boolean;
  WasExistingConfig: Boolean;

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
    DescMemo.Text := 'Bundled mpv player (~35 MB download): tracked playback with resume via the mpv IPC pipe. Leave unchecked to use your own installed VLC/mpv instead.';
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

function ConfigDir(): String;
begin
  { Installed (non-portable) layout: %APPDATA%\CircleFlix for
    config.json and %LOCALAPPDATA%\CircleFlix for state. }
  Result := ExpandConstant('{userappdata}\CircleFlix');
end;

function IsExistingInstall(): Boolean;
var
  S: String;
begin
  { An earlier CircleFlix install is registered under the same AppId
    (per-user installs land in HKCU, machine-wide ones in HKLM).
    No app-dir fallback: the app constant is not initialized yet
    during InitializeWizard and expanding it here is fatal. }
  Result :=
    RegQueryStringValue(HKCU,
      'Software\Microsoft\Windows\CurrentVersion\Uninstall\{4E5B6F77-E334-4421-8BF1-7431518C5637}_is1',
      'InstallLocation', S) and (S <> '');
  if not Result then
    Result :=
      RegQueryStringValue(HKLM,
        'Software\Microsoft\Windows\CurrentVersion\Uninstall\{4E5B6F77-E334-4421-8BF1-7431518C5637}_is1',
        'InstallLocation', S) and (S <> '');
end;

procedure InitializeWizard;
begin
  { Captured before install: an existing config marks an upgrade, which
    seeds onboarded=true post-install so upgraders never see the wizard. }
  WasExistingConfig := FileExists(ConfigDir() + '\config.json');
  { Upgrade path: 0.5.0 shipped the bundled components outside any
    type, so they started unchecked and Inno remembers that choice
    across upgrades. Re-select them so 0.6.0's recommended setup
    actually arrives on upgrade; wizard users can still uncheck
    them on the components page. }
  if IsExistingInstall then
  begin
    Log('existing CircleFlix install detected; selecting bundled components for upgrade');
    WizardSelectComponents('mpv,ffmpeg');
  end;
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
    DescMemo.Text := 'Bundled mpv player (~35 MB download): tracked playback with resume via the mpv IPC pipe. Leave unchecked to use your own installed VLC/mpv instead.';
  end;

  { Library folder page: defaults to the user's Videos folder (the same
    Path.home()/Videos default the app itself uses). The choice is
    consumed in CurStepChanged (ssPostInstall) by
    `CircleFlix.exe configure --library <choice>`, which persists it
    through the app's own config layer only when no config.json exists
    yet; silent installs keep the default. }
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
  { Graceful first: taskkill without /F sends WM_CLOSE to the tray exe.
    Poll briefly via tasklist, then force with the process tree (/T, so
    a spawned aria2c child is taken down with it). The app keeps no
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

{ Runs the app's own CLI and returns its first stdout line ('' on any
  failure). cmd.exe is needed for output redirection; the inner exe path
  is quoted twice (cmd /c quoting plus the path's own quotes). }
function RunCircleFlixCLI(Params: String): String;
var
  ResultCode: Integer;
  ProbeFile: String;
  Lines: TArrayOfString;
begin
  Result := '';
  ProbeFile := ExpandConstant('{tmp}\circleflix-cli.txt');
  DeleteFile(ProbeFile);
  if not Exec(
      'cmd.exe',
      '/c ""' + ExpandConstant('{app}\CircleFlix.exe') + '" ' + Params + ' > "' + ProbeFile + '""',
      '', SW_HIDE, ewWaitUntilTerminated, ResultCode) then
  begin
    Log('circleflix ' + Params + ': could not execute');
    exit;
  end;
  if ResultCode <> 0 then
  begin
    Log('circleflix ' + Params + ': exit code ' + IntToStr(ResultCode));
    exit;
  end;
  if LoadStringsFromFile(ProbeFile, Lines) and (GetArrayLength(Lines) > 0) then
    Result := Trim(Lines[0]);
end;

function HasExistingConfig(): Boolean;
begin
  { config.json is the only config source the Go binary reads. Legacy
    .env/settings.json files are ignored by the app, so they must not
    block seeding the wizard library choice. }
  Result := FileExists(ConfigDir() + '\config.json');
end;

procedure SeedLibraryConfig;
var
  Library: String;
begin
  { The installer never edits config files: the app's `configure`
    subcommand persists the wizard choice through the same config layer
    the server uses. Skip when config.json already exists so an in-app
    library choice is never reverted on upgrade. }
  if HasExistingConfig() then
  begin
    Log('existing CircleFlix config found; keeping the existing library choice');
    exit;
  end;
  Library := LibPage.Values[0];
  if RunCircleFlixCLI('configure --library "' + Library + '"') <> '' then
    Log('seeded library via configure: ' + Library);
end;

{ ---- user PATH management (opt-in task) ---------------------------------
  Append-only and segment-scoped: the existing HKCU PATH value is
  backed up verbatim next to the install, exactly one new segment is
  added, and the registry value is read back and compared before the
  change is kept. Any mismatch restores the backup. setx is never
  used (it truncates long values). }

function SplitPathValue(const S: String): TArrayOfString;
var
  Parts: TArrayOfString;
  Start: Integer;
  I: Integer;
begin
  SetArrayLength(Parts, 0);
  Start := 1;
  for I := 1 to Length(S) do
    if S[I] = ';' then
    begin
      SetArrayLength(Parts, GetArrayLength(Parts) + 1);
      Parts[GetArrayLength(Parts) - 1] := Copy(S, Start, I - Start);
      Start := I + 1;
    end;
  SetArrayLength(Parts, GetArrayLength(Parts) + 1);
  Parts[GetArrayLength(Parts) - 1] := Copy(S, Start, Length(S) - Start + 1);
  Result := Parts;
end;

function JoinPathValue(const Parts: TArrayOfString): String;
var
  I: Integer;
  S: String;
begin
  S := '';
  for I := 0 to GetArrayLength(Parts) - 1 do
  begin
    if I > 0 then
      S := S + ';';
    S := S + Parts[I];
  end;
  Result := S;
end;

function PathHasSegment(const S, Seg: String): Boolean;
var
  Parts: TArrayOfString;
  I: Integer;
begin
  Parts := SplitPathValue(S);
  Result := False;
  for I := 0 to GetArrayLength(Parts) - 1 do
    if Parts[I] = Seg then
      Result := True;
end;

function RemovePathSegment(const S, Seg: String): String;
var
  Parts: TArrayOfString;
  Kept: TArrayOfString;
  I: Integer;
begin
  Parts := SplitPathValue(S);
  SetArrayLength(Kept, 0);
  for I := 0 to GetArrayLength(Parts) - 1 do
    if Parts[I] <> Seg then
    begin
      SetArrayLength(Kept, GetArrayLength(Kept) + 1);
      Kept[GetArrayLength(Kept) - 1] := Parts[I];
    end;
  Result := JoinPathValue(Kept);
end;

function ReadUserPathValue(var S: String; var Absent: Boolean): Boolean;
begin
  { A missing Path value reads as an empty, absent value (backup
    records that fact); any other read outcome yields the value. }
  Absent := not RegQueryStringValue(HKCU, 'Environment', 'Path', S);
  if Absent then
    S := '';
  Result := True;
end;

procedure BroadcastEnvironmentChange;
var
  ScriptPath: String;
  Script: String;
  ResultCode: Integer;
begin
  { WM_SETTINGCHANGE so newly opened terminals pick up the PATH. }
  Script :=
    'Add-Type -TypeDefinition @' + '''' + #13#10 +
    'using System; using System.Runtime.InteropServices;' + #13#10 +
    'public static class CFNative {' + #13#10 +
    '  [DllImport(""user32.dll"", CharSet=CharSet.Auto, SetLastError=true)]' + #13#10 +
    '  public static extern IntPtr SendMessageTimeout(IntPtr h, uint m, UIntPtr w, string l, uint f, uint t, out UIntPtr r);' + #13#10 +
    '}' + #13#10 +
    '@' + '''' + #13#10 +
    '$r = [UIntPtr]::Zero' + #13#10 +
    '[void][CFNative]::SendMessageTimeout([IntPtr](-1), 0x001A, [UIntPtr]::Zero, ''Environment'', 2, 5000, [ref]$r)' + #13#10;
  ScriptPath := ExpandConstant('{tmp}\circleflix-broadcast.ps1');
  if SaveStringToFile(ScriptPath, Script, False) then
    Exec('powershell.exe', '-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' + ScriptPath + '"', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
end;

function WriteUserPathVerified(const OldValue, NewValue: String; const WasAbsent: Boolean; const BackupFile: String): Boolean;
var
  ReadBack: String;
  ReadAbsent: Boolean;
begin
  Result := False;
  { Backup before write: verbatim old value, first line of the file. }
  if not SaveStringToFile(BackupFile, OldValue + #13#10, False) then
  begin
    Log('PATH backup write failed: ' + BackupFile);
    if not SilentMode() then
      MsgBox('CircleFlix could not back up your PATH (' + BackupFile + '), so it was left unchanged.', mbError, MB_OK);
    exit;
  end;
  if not RegWriteStringValue(HKCU, 'Environment', 'Path', NewValue) then
  begin
    Log('PATH registry write failed');
    if not SilentMode() then
      MsgBox('CircleFlix could not update your PATH. Your backup is at ' + BackupFile + '.', mbError, MB_OK);
    exit;
  end;
  { Read-back verification: the stored value must equal the intended
    one exactly, segments and all; otherwise restore the backup. }
  if not ReadUserPathValue(ReadBack, ReadAbsent) or (ReadBack <> NewValue) then
  begin
    Log('PATH read-back mismatch; restoring backup');
    if WasAbsent then
      RegDeleteValue(HKCU, 'Environment', 'Path')
    else
      RegWriteStringValue(HKCU, 'Environment', 'Path', OldValue);
    if not SilentMode() then
      MsgBox('Your PATH did not verify after the change, so the original value was restored. Backup: ' + BackupFile, mbError, MB_OK);
    exit;
  end;
  Result := True;
end;

procedure AddToUserPath;
var
  OldValue: String;
  NewValue: String;
  WasAbsent: Boolean;
  AppDir: String;
begin
  if not WizardIsTaskSelected('addtopath') then
    exit;
  AppDir := ExpandConstant('{app}');
  ReadUserPathValue(OldValue, WasAbsent);
  if PathHasSegment(OldValue, AppDir) then
  begin
    Log('PATH already contains ' + AppDir + '; leaving unchanged');
    exit;
  end;
  { Always append with a separator segment: a trailing ';' in the old
    value is an empty final segment, and keeping it makes add/remove
    round-trip byte-identical. }
  if OldValue = '' then
    NewValue := AppDir
  else
    NewValue := OldValue + ';' + AppDir;
  if Length(NewValue) > 2047 then
  begin
    Log('PATH would exceed 2047 chars; refusing to modify it');
    if not SilentMode() then
      MsgBox('Your PATH is too long to add CircleFlix safely (2047 character limit). It was left unchanged; add ' + AppDir + ' manually if you wish.', mbError, MB_OK);
    exit;
  end;
  if WriteUserPathVerified(OldValue, NewValue, WasAbsent, AppDir + '\circleflix-path-backup.txt') then
  begin
    Log('added ' + AppDir + ' to user PATH');
    BroadcastEnvironmentChange;
  end;
end;

procedure RemoveFromUserPath;
var
  OldValue: String;
  NewValue: String;
  WasAbsent: Boolean;
  AppDir: String;
begin
  AppDir := ExpandConstant('{app}');
  ReadUserPathValue(OldValue, WasAbsent);
  if WasAbsent or not PathHasSegment(OldValue, AppDir) then
    exit;
  NewValue := RemovePathSegment(OldValue, AppDir);
  if WriteUserPathVerified(OldValue, NewValue, False, AppDir + '\circleflix-path-backup.txt') then
  begin
    Log('removed ' + AppDir + ' from user PATH');
    BroadcastEnvironmentChange;
  end;
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
  begin
    SeedLibraryConfig;
    if WasExistingConfig then
    begin
      { Upgrade: mark onboarded through the app CLI (the installer
        never edits config files itself). }
      if RunCircleFlixCLI('configure --onboarded') <> '' then
        Log('seeded onboarded=true for existing install');
    end;
    AddToUserPath;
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

{ Effective library path for the wipe path: ask the app's CLI
  (`configure --print-library`), falling back to the app default when the
  CLI is unavailable (exe already removed or config unreadable). The
  fallback only matters when the user explicitly opted into wiping data. }
function LibraryPathFromConfig(): String;
var
  Value: String;
begin
  Value := RunCircleFlixCLI('configure --print-library');
  if Value <> '' then
    Result := Value
  else
    Result := DefaultLibraryDir();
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
  ConfigDirPath: String;
  StateDir: String;
begin
  if CurUninstallStep = usUninstall then
  begin
    CloseRunningCircleFlix;
    DeleteAutostartTask;
    RemoveFromUserPath;
    { Shortcuts in the user programs and desktop folders are removed by
      the uninstaller itself for entries declared in [Icons]. }
    if WipeData then
    begin
      ConfigDirPath := ConfigDir();
      StateDir := ExpandConstant('{localappdata}\CircleFlix');
      DeleteTreeByCmd(StateDir);
      DeleteTreeByCmd(LibraryPathFromConfig());
      DeleteTreeByCmd(ConfigDirPath);
    end;
  end;
end;
