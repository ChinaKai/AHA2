#ifndef MyAppVersion
  #define MyAppVersion "dev"
#endif
#ifndef SourceExe
  #define SourceExe "..\..\dist\aha2-windows-amd64.exe"
#endif
#ifndef SourceTrayExe
  #define SourceTrayExe "..\..\dist\aha2-tray-windows-amd64.exe"
#endif
#ifndef SourceBrowserHost
  #define SourceBrowserHost "..\..\dist\browser-host"
#endif
#ifndef SourceNodeExe
  #define SourceNodeExe "..\..\dist\node\node.exe"
#endif
#ifndef SourceNodeLicense
  #define SourceNodeLicense "..\..\dist\node\LICENSE"
#endif
#ifndef SourceManifest
  #define SourceManifest "..\..\dist\release-manifest.json"
#endif
#ifndef OutputDir
  #define OutputDir "..\..\dist\installer"
#endif
#define AppName "AHA2"
#define AHA2AppId "{D23028A1-597D-4D7B-BB12-E29A58AC53A8}"
#define ListenAddress "127.0.0.1:8766"

[Setup]
; The Windows package ships a single per-user installer. It never requests
; elevation: the program goes under the current user's LocalAppData and the
; login task runs with that same user's limited token.
AppId={{#AHA2AppId}
AppName={#AppName}
AppVersion={#MyAppVersion}
AppPublisher=AHA2
DefaultDirName={localappdata}\Programs\AHA2
DefaultGroupName=AHA2
DisableProgramGroupPage=yes
DisableDirPage=no
PrivilegesRequired=lowest
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
OutputDir={#OutputDir}
OutputBaseFilename=AHA2-Setup-User-x64
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
UninstallDisplayIcon={app}\aha2.exe
CloseApplications=yes
RestartApplications=no

[Files]
Source: "{#SourceExe}"; DestDir: "{app}"; DestName: "aha2.exe"; Flags: ignoreversion
Source: "{#SourceTrayExe}"; DestDir: "{app}"; DestName: "aha2-tray.exe"; Flags: ignoreversion
Source: "{#SourceBrowserHost}\*"; DestDir: "{app}\browser-host"; Flags: ignoreversion recursesubdirs createallsubdirs
Source: "{#SourceNodeExe}"; DestDir: "{app}\node"; DestName: "node.exe"; Flags: ignoreversion
Source: "{#SourceNodeLicense}"; DestDir: "{app}\node"; DestName: "LICENSE"; Flags: ignoreversion
; Deployment reads {app}\release-manifest.json and verifies every packaged file
; hash against it. Install the exact package bytes; never rewrite the manifest.
Source: "{#SourceManifest}"; DestDir: "{app}"; DestName: "release-manifest.json"; Flags: ignoreversion
Source: "Register-AHA2UserTask.ps1"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\third_party\hysteria\LICENSE.md"; DestDir: "{app}\licenses"; DestName: "Hysteria-LICENSE.txt"; Flags: ignoreversion
Source: "..\..\third_party\yaml-v3\LICENSE"; DestDir: "{app}\licenses"; DestName: "yaml-v3-LICENSE.txt"; Flags: ignoreversion
Source: "..\..\third_party\yaml-v3\NOTICE"; DestDir: "{app}\licenses"; DestName: "yaml-v3-NOTICE.txt"; Flags: ignoreversion
Source: "..\..\third_party\xray-core\LICENSE"; DestDir: "{app}\licenses"; DestName: "Xray-core-MPL-2.0.txt"; Flags: ignoreversion
Source: "..\..\third_party\xray-core\README.AHA2.md"; DestDir: "{app}\licenses"; DestName: "Xray-core-SOURCE.txt"; Flags: ignoreversion
#ifdef SourceFeishuPlugin
; The data directory and its plugin are shared across installation paths.
Source: "{#SourceFeishuPlugin}"; DestDir: "{code:SelectedDataDir}\plugins\channels\feishu"; DestName: "aha2-channel-feishu.exe"; Flags: ignoreversion uninsneveruninstall
Source: "{#SourceFeishuManifest}"; DestDir: "{code:SelectedDataDir}\plugins\channels\feishu"; DestName: "plugin.json"; Flags: ignoreversion uninsneveruninstall
#endif

[InstallDelete]
Type: files; Name: "{app}\Run-AHA2User.vbs"
; The machine-level data-directory ACL helper is no longer installed. Remove a
; copy an older install left behind so it cannot be mistaken for a live script.
Type: files; Name: "{app}\Prepare-AHA2DataDir.ps1"
; The packaged browser host is upgraded as a whole directory. Remove the old
; tree first so a dependency dropped by a newer Playwright version does not
; linger and shadow the new one.
Type: filesandordirs; Name: "{app}\browser-host"
; The bundled Node runtime is upgraded as a whole directory as well.
Type: filesandordirs; Name: "{app}\node"
; Older releases installed prebuilt Agent API stdio helpers here. The helper is
; now a Node script embedded in aha2.exe, so the directory is dead weight (tens
; of megabytes) and is removed on upgrade.
Type: filesandordirs; Name: "{app}\agent-proxy"
; The previous release created "启动 AHA2" pointing at schtasks.exe. Inno only
; removes shortcuts it created in this run, so without this the old entry survives
; an upgrade and the Start menu shows both it and the new entries.
Type: files; Name: "{group}\启动 AHA2.lnk"

[Icons]
; Two distinct entries, because they do different things and Inno silently keeps
; only the last one when names collide.
;   打开 AHA2  -- opens the running instance's web interface.
;   AHA2       -- starts the tray, which owns the server process. This is also the
;                 entry that carries the AHA2 icon; it used to point at
;                 schtasks.exe, so the Start menu showed the generic Windows task
;                 icon under the name "启动 AHA2".
; If an instance is already running, the tray exits on its single-instance lock
; rather than starting a second one. Use 打开 AHA2 in that case.
Name: "{group}\AHA2"; Filename: "{app}\aha2-tray.exe"; Parameters: "{code:TrayParameters|}"; WorkingDir: "{app}"; IconFilename: "{app}\aha2-tray.exe"; Flags: runminimized
Name: "{group}\打开 AHA2"; Filename: "{code:LocalManagementURL}"; IconFilename: "{app}\aha2-tray.exe"
Name: "{group}\卸载 AHA2"; Filename: "{uninstallexe}"

[Run]
Filename: "{code:LocalManagementURL}"; Description: "打开 AHA2 管理页面"; Flags: postinstall shellexec skipifsilent runasoriginaluser

[Code]
const
  AHA2UserTaskName = 'AHA2 User';
  AHA2UninstallKey = 'Software\Microsoft\Windows\CurrentVersion\Uninstall\{#AHA2AppId}_is1';

var
  DataDirPage: TInputDirWizardPage;
  ListenModePage: TInputOptionWizardPage;
  PortPage: TInputQueryWizardPage;
  LANPage: TInputQueryWizardPage;
  UserTaskWasPresent: Boolean;
  UserProcessWasRunning: Boolean;
  InstallCommitted: Boolean;
  { Set only once the install step has actually begun. Everything the rollback in
    DeinitializeSetup undoes — stopping processes, disabling and removing the
    login task — happens at that step and not before, so this is what decides
    whether there is anything to roll back. }
  InstallStarted: Boolean;
  ExistingTaskArgumentsLoaded: Boolean;
  ExistingTaskArguments: String;

function SelectedDataDir(Param: String): String;
begin
  Result := Trim(DataDirPage.Values[0]);
end;

function SelectedPort(): String;
begin
  Result := Trim(PortPage.Values[0]);
end;

function SelectedListenHost(): String;
begin
  if ListenModePage.SelectedValueIndex = 0 then
    Result := '127.0.0.1'
  else
    Result := Trim(LANPage.Values[0]);
end;

function SelectedListenAddress(): String;
begin
  Result := SelectedListenHost() + ':' + SelectedPort();
end;

function LocalManagementURL(Param: String): String;
begin
  Result := 'http://127.0.0.1:' + SelectedPort();
end;

function LocalHealthURL(): String;
begin
  Result := LocalManagementURL('') + '/healthz';
end;

{ Agent API is deliberately not configurable from the installer. The server
  derives its base URL from the listen address, and the value it derives is the
  one the reverse tunnel needs. Accepting a URL here would override that derived
  value and would also gate the insecure-HTTP permission on the wrong address, so
  a URL typed into the wizard could only make the result worse. Anyone who truly
  needs a fixed address, such as behind an HTTPS reverse proxy, can still set one
  on the running instance. }

function TrayParameters(Param: String): String;
begin
  Result := '--server "' + ExpandConstant('{app}\aha2.exe') + '" --listen "' +
    SelectedListenAddress() + '" --data-dir "' + SelectedDataDir('') + '"';
end;

function RegisterUserTaskParameters(Param: String): String;
begin
  Result := '-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
    ExpandConstant('{app}\Register-AHA2UserTask.ps1') + '" -TrayExecutable "' +
    ExpandConstant('{app}\aha2-tray.exe') + '" -ServerExecutable "' +
    ExpandConstant('{app}\aha2.exe') + '" -Listen "' + SelectedListenAddress() +
    '" -DataDir "' + SelectedDataDir('') + '"';
end;

function QuotedArgumentValue(const Arguments, Name: String): String;
var
  Marker, Tail: String;
  StartPos, EndPos: Integer;
begin
  Result := '';
  Marker := Name + ' "';
  StartPos := Pos(Marker, Arguments);
  if StartPos = 0 then
    Exit;
  Tail := Copy(Arguments, StartPos + Length(Marker), MaxInt);
  EndPos := Pos('"', Tail);
  if EndPos > 0 then
    Result := Trim(Copy(Tail, 1, EndPos - 1));
end;

function ExistingUserTaskCommandLine(): String;
var
  ResultCode: Integer;
  Output: TExecOutput;
begin
  if ExistingTaskArgumentsLoaded then
  begin
    Result := ExistingTaskArguments;
    Exit;
  end;
  ExistingTaskArgumentsLoaded := True;
  ExistingTaskArguments := '';
  try
    if ExecAndCaptureOutput(
      ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'),
      '-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "' +
      '$task=Get-ScheduledTask -TaskName ''' + AHA2UserTaskName + ''' -ErrorAction SilentlyContinue;' +
      'if($task){[Console]::Out.Write([string]$task.Actions[0].Arguments)}"',
      '', SW_SHOWNORMAL, ewWaitUntilTerminated, ResultCode, Output) and
      (ResultCode = 0) and (not Output.Error) and
      (GetArrayLength(Output.StdOut) > 0) then
    begin
      ExistingTaskArguments := Trim(Output.StdOut[0]);
      if ExistingTaskArguments <> '' then
        Log('Using the existing AHA2 user task configuration for the upgrade wizard.');
    end;
  except
    Log('Could not inspect the existing AHA2 user task configuration: ' + GetExceptionMessage);
    ExistingTaskArguments := '';
  end;
  Result := ExistingTaskArguments;
end;

function ExistingUserTaskDataDir(): String;
begin
  Result := QuotedArgumentValue(ExistingUserTaskCommandLine(), '--data-dir');
  if Result <> '' then
    Log('Using the existing AHA2 user task data directory for the upgrade wizard.');
end;

function ExistingUserTaskListenAddress(): String;
begin
  Result := QuotedArgumentValue(ExistingUserTaskCommandLine(), '--listen');
  if Result <> '' then
    Log('Using the existing AHA2 user task listen address for the upgrade wizard.');
end;

function IsLANMode(): Boolean;
begin
  Result := ListenModePage.SelectedValueIndex = 1;
end;

function IsIPv4Address(const Value: String): Boolean;
var
  Index, Parts, PartValue, Digits: Integer;
  Current: Char;
begin
  Result := False;
  if Value = '' then
    Exit;
  Parts := 1;
  PartValue := 0;
  Digits := 0;
  for Index := 1 to Length(Value) do
  begin
    Current := Value[Index];
    if Current = '.' then
    begin
      if (Digits = 0) or (PartValue > 255) then
        Exit;
      Parts := Parts + 1;
      PartValue := 0;
      Digits := 0;
    end
    else
    begin
      if (Current < '0') or (Current > '9') then
        Exit;
      PartValue := (PartValue * 10) + Ord(Current) - Ord('0');
      Digits := Digits + 1;
      if (Digits > 3) or (PartValue > 255) then
        Exit;
    end;
  end;
  Result := (Parts = 4) and (Digits > 0) and (PartValue <= 255);
end;

procedure InitializeWizard();
var
  PreviousMode, ExplicitDataDir, TaskDataDir, PreviousDataDir: String;
  TaskListenAddress, TaskListenHost, TaskListenPort: String;
  ListenSeparator: Integer;
begin
  DataDirPage := CreateInputDirPage(wpSelectDir,
    '选择数据目录', 'AHA2 的持久数据保存在哪里？',
    '数据库、配置、密钥和日志将保存在此目录。升级和卸载不会自动删除该目录。',
    False, SetupMessage(msgNewFolderName));
  DataDirPage.Add('');
  ExplicitDataDir := Trim(ExpandConstant('{param:DATADIR|}'));
  TaskDataDir := ExistingUserTaskDataDir();
  PreviousDataDir := GetPreviousData('DataDir', ExpandConstant('{localappdata}\AHA2'));
  if ExplicitDataDir <> '' then
    DataDirPage.Values[0] := ExplicitDataDir
  else if TaskDataDir <> '' then
    DataDirPage.Values[0] := TaskDataDir
  else
    DataDirPage.Values[0] := PreviousDataDir;

  TaskListenAddress := ExistingUserTaskListenAddress();
  ListenSeparator := Pos(':', TaskListenAddress);
  if ListenSeparator > 0 then
  begin
    TaskListenHost := Trim(Copy(TaskListenAddress, 1, ListenSeparator - 1));
    TaskListenPort := Trim(Copy(TaskListenAddress, ListenSeparator + 1, MaxInt));
  end;

  ListenModePage := CreateInputOptionPage(DataDirPage.ID,
    '选择访问范围', '谁可以访问 AHA2？',
    '推荐仅本机访问。只有明确需要其他设备访问时才启用局域网模式。', True, False);
  ListenModePage.Add('仅本机访问（127.0.0.1）');
  ListenModePage.Add('允许局域网访问');
  PreviousMode := GetPreviousData('ListenMode', 'local');
  if TaskListenHost <> '' then
  begin
    if TaskListenHost = '127.0.0.1' then
      PreviousMode := 'local'
    else
      PreviousMode := 'lan';
  end;
  if PreviousMode = 'lan' then
    ListenModePage.SelectedValueIndex := 1
  else
    ListenModePage.SelectedValueIndex := 0;

  PortPage := CreateInputQueryPage(ListenModePage.ID,
    '选择端口', 'AHA2 使用哪个 HTTP 端口？',
    '端口范围为 1 到 65535，默认使用 8766。');
  PortPage.Add('端口：', False);
  if TaskListenPort <> '' then
    PortPage.Values[0] := TaskListenPort
  else
    PortPage.Values[0] := GetPreviousData('Port', '8766');

  LANPage := CreateInputQueryPage(PortPage.ID,
    '配置局域网监听', '选择监听的 IPv4 地址',
    '使用 0.0.0.0 监听所有网卡，或填写一张网卡的具体 IPv4 地址。');
  LANPage.Add('监听 IPv4：', False);
  if (TaskListenHost <> '') and (TaskListenHost <> '127.0.0.1') then
    LANPage.Values[0] := TaskListenHost
  else
    LANPage.Values[0] := GetPreviousData('ListenHost', '0.0.0.0');

  { No firewall page. A per-user install runs without elevation and cannot
    create Windows firewall rules; LAN mode is left to the owner's own network
    policy. }

  { No Agent API page. Left unset, the server derives its Agent API base URL from
    the listen address (127.0.0.1 for a wildcard bind), and that loopback address
    is exactly what the reverse tunnel gate expects: for an SSH workspace the
    tunnel replaces it with a per-Turn port the workspace can actually reach. The
    old page asked the user to answer a question AHA can answer itself, and an
    answer typed here could only make things worse. }
end;

function ShouldSkipPage(PageID: Integer): Boolean;
begin
  Result := (not IsLANMode()) and (PageID = LANPage.ID);
end;

function NextButtonClick(CurPageID: Integer): Boolean;
var
  Port: Integer;
begin
  Result := True;
  if CurPageID = DataDirPage.ID then
  begin
    if (SelectedDataDir('') = '') or (ExtractFileDrive(SelectedDataDir('')) = '') or
      (Copy(SelectedDataDir(''), 1, 2) = '\\') or (Pos('"', SelectedDataDir('')) > 0) then
    begin
      MsgBox('请选择当前登录用户可写的本机绝对数据目录；SQLite 数据目录不能使用网络共享路径。', mbError, MB_OK);
      Result := False;
    end;
  end
  else if CurPageID = PortPage.ID then
  begin
    Port := StrToIntDef(SelectedPort(), 0);
    if (Port < 1) or (Port > 65535) then
    begin
      MsgBox('端口必须是 1 到 65535 之间的整数。', mbError, MB_OK);
      Result := False;
    end;
  end
  else if (CurPageID = LANPage.ID) and (not IsIPv4Address(SelectedListenHost())) then
  begin
    MsgBox('请输入 IPv4 地址，例如 0.0.0.0 或 192.168.1.10。', mbError, MB_OK);
    Result := False;
  end
  ;
end;

procedure RegisterPreviousData(PreviousDataKey: Integer);
begin
  SetPreviousData(PreviousDataKey, 'DataDir', SelectedDataDir(''));
  if IsLANMode() then
    SetPreviousData(PreviousDataKey, 'ListenMode', 'lan')
  else
    SetPreviousData(PreviousDataKey, 'ListenMode', 'local');
  SetPreviousData(PreviousDataKey, 'Port', SelectedPort());
  SetPreviousData(PreviousDataKey, 'ListenHost', Trim(LANPage.Values[0]));
  { Agent API is not a wizard input, so nothing to carry over between runs.
    A stale AgentAPIURL left in the registry from an older version would still be
    read by the page initialisation that no longer exists, so make sure it is
    cleared rather than inherited. }
  SetPreviousData(PreviousDataKey, 'AgentAPIURL', '');
end;

function RunScheduledTask(const Arguments: String): Boolean;
var
  ResultCode: Integer;
begin
  Result := Exec(ExpandConstant('{sys}\schtasks.exe'), Arguments, '', SW_HIDE,
    ewWaitUntilTerminated, ResultCode) and (ResultCode = 0);
end;

function UserTaskExists(): Boolean;
begin
  Result := RunScheduledTask('/Query /TN "' + AHA2UserTaskName + '"');
end;

procedure StopAHA2UserTask();
begin
  if UserTaskExists() then
  begin
    RunScheduledTask('/Change /Disable /TN "' + AHA2UserTaskName + '"');
    RunScheduledTask('/End /TN "' + AHA2UserTaskName + '"');
  end;
end;

function RunAppScopedPowerShell(const Script: String): Integer;
var
  AppPath, PathChars, ScopeScript: String;
  Index, ResultCode: Integer;
begin
  AppPath := ExpandConstant('{app}');
  { Pass path characters as data so quotes in a directory name cannot affect
    either Windows command-line parsing or the PowerShell script. }
  PathChars := '';
  for Index := 1 to Length(AppPath) do
  begin
    if Index > 1 then
      PathChars := PathChars + ',';
    PathChars := PathChars + IntToStr(Ord(AppPath[Index]));
  end;
  ScopeScript := '$ErrorActionPreference=''Stop'';' +
    'function Get-NormalizedPath([string]$path){' +
      'if($path -notmatch ''^(?:[a-z]:[\\/]|[\\/]{2})''){return ''''};' +
      'try{return [IO.Path]::GetFullPath($path).TrimEnd([char]92)}catch{return ''''}};' +
    '$app=Get-NormalizedPath (-join [char[]](' + PathChars + '));if(!$app){exit 1};' +
    '$prefix=$app+[char]92;' +
    'function Test-AppPath([string]$path){' +
      'return (Get-NormalizedPath $path).StartsWith($prefix,[StringComparison]::OrdinalIgnoreCase)};';
  Result := -1;
  if Exec(ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'),
    '-NoLogo -NoProfile -NonInteractive -Command "' + ScopeScript + Script + '"',
    '', SW_HIDE, ewWaitUntilTerminated, ResultCode) then
    Result := ResultCode;
end;

procedure RemoveAHA2UserTask();
var
  ResultCode: Integer;
begin
  ResultCode := RunAppScopedPowerShell(
    '$task=Get-ScheduledTask -TaskName ''' + AHA2UserTaskName + ''' -TaskPath ''\'' -ErrorAction SilentlyContinue;' +
    'if(!$task){exit 3};' +
    'if(@($task.Actions).Count -ne 1){exit 4};' +
    '$action=$task.Actions[0];$exe=([string]$action.Execute).Trim([char]34);' +
    'if(!(Test-AppPath $exe) -or [IO.Path]::GetFileName($exe) -ine ''aha2-tray.exe''){exit 4};' +
    '$arguments=[string]$action.Arguments;' +
    '$switches=[regex]::Matches($arguments,''(?i)(?:^|\s)--server(?=\s|=|$)'');' +
    'if($switches.Count -gt 0){' +
      '$server=[regex]::Matches($arguments,''(?i)(?:^|\s)--server\s+\x22([^\x22]+)\x22(?=\s|$)'');' +
      'if($switches.Count -ne 1 -or $server.Count -ne 1 -or !(Test-AppPath $server[0].Groups[1].Value)){exit 4}};' +
    'Disable-ScheduledTask -InputObject $task | Out-Null;' +
    'Stop-ScheduledTask -InputObject $task -ErrorAction SilentlyContinue;' +
    'Unregister-ScheduledTask -InputObject $task -Confirm:$false;exit 0');
  case ResultCode of
    0: Log('Removed the AHA2 login task for this installation.');
    3: Log('No accessible root AHA2 login task was found.');
    4: Log('Skipped the AHA2 login task because its action does not resolve to this installation.');
  else
    Log('Could not remove the AHA2 login task, PowerShell exit code ' + IntToStr(ResultCode) + '.');
  end;
end;

function AHA2IsHealthy(): Boolean;
var
  Request: Variant;
  ResponseText: String;
begin
  Result := False;
  try
    Request := CreateOleObject('WinHttp.WinHttpRequest.5.1');
    Request.SetTimeouts(2000, 2000, 2000, 2000);
    Request.Open('GET', LocalHealthURL(), False);
    Request.Send('');
    ResponseText := Request.ResponseText;
    Result := (Request.Status = 200) and
      (Pos('"service":"aha2"', ResponseText) > 0);
  except
    Result := False;
  end;
end;

procedure WaitForAHA2Health();
var
  Attempt: Integer;
begin
  for Attempt := 1 to 60 do
  begin
    if AHA2IsHealthy() then
      Exit;
    Sleep(500);
  end;
  RaiseException('AHA2 登录任务已启动，但 30 秒内健康检查未通过。');
end;

function StopInstalledUserProcesses(): Boolean;
var
  ResultCode: Integer;
  Script: String;
begin
  { AHA2 has one login task. Stop both the current and any previous-install-path
    runtimes before replacing files. Kill each AHA2 process tree so backend CLI
    descendants cannot keep a Codex thread-store writer alive across upgrade. }
  Script := '$items=@(Get-Process -Name ''aha2-tray'',''aha2'' -ErrorAction SilentlyContinue);' +
    'if($items.Count -eq 0){exit 3};' +
    'foreach($item in $items){& taskkill.exe /PID $item.Id /T /F 2>$null | Out-Null};' +
    'Start-Sleep -Milliseconds 500;exit 0';
  Result := Exec(ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'),
    '-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "' + Script + '"',
    '', SW_HIDE, ewWaitUntilTerminated, ResultCode) and (ResultCode = 0);
end;

procedure StopUninstallUserProcesses();
var
  ResultCode: Integer;
begin
  { Upgrade stops the full runtime tree. Uninstall can only stop processes
    whose executables are known to live under this installation. }
  ResultCode := RunAppScopedPowerShell(
    '$filter=''Name={0}aha2.exe{0} OR Name={0}aha2-tray.exe{0} OR Name={0}node.exe{0}'' -f [char]34;' +
    '$items=Get-CimInstance -ClassName Win32_Process -Filter $filter;' +
    'foreach($item in $items){' +
      'if(!(Test-AppPath $item.ExecutablePath)){continue};' +
      'if($item.Name -ieq ''node.exe'' -and (Get-NormalizedPath $item.ExecutablePath) -ine ($prefix+''node\node.exe'')){continue};' +
      'Stop-Process -Id $item.ProcessId -Force -ErrorAction SilentlyContinue};exit 0');
  if ResultCode <> 0 then
    Log('Could not inspect this installation''s processes, PowerShell exit code ' + IntToStr(ResultCode) + '.');
end;

function StartInstalledUserProcess(): Boolean;
var
  ResultCode: Integer;
begin
  Result := ExecAsOriginalUser(
    ExpandConstant('{app}\aha2-tray.exe'), TrayParameters(''), ExpandConstant('{app}'),
    SW_HIDE, ewNoWait, ResultCode);
end;

procedure ConfigureAHA2UserTask();
var
  ResultCode: Integer;
begin
  { A caller that already has the
    authoritative listen and data-directory arguments registers the login
    task itself and passes SKIPUSERTASK=1.
    Silent upgrades otherwise reuse stale wizard values and can reject an
    already-correct ACL-protected task. }
  if CompareText(ExpandConstant('{param:SKIPUSERTASK|0}'), '1') = 0 then
    Exit;
  { A manual per-user upgrade must preserve an existing login task. Its action
    is the authoritative runtime configuration and may be owner-startable but
    ACL-protected against Register-ScheduledTask -Force. The caller performs
    stricter post-install validation when explicit settings change. }
  if UserTaskWasPresent then
  begin
    Log('Existing AHA2 user task will be preserved for per-user upgrade.');
    if not RunScheduledTask('/Change /Enable /TN "' + AHA2UserTaskName + '"') then
      RaiseException('无法重新启用已有 AHA2 登录任务。');
    Exit;
  end;
  if not ExecAsOriginalUser(
    ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'),
    RegisterUserTaskParameters(''), ExpandConstant('{app}'), SW_HIDE,
    ewWaitUntilTerminated, ResultCode) or (ResultCode <> 0) then
  begin
    if not UserTaskWasPresent then
      RemoveAHA2UserTask();
    RaiseException('无法为原始登录用户注册 AHA2 登录任务。');
  end;
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssInstall then
  begin
    InstallStarted := True;
    UserTaskWasPresent := UserTaskExists();
    UserProcessWasRunning := StopInstalledUserProcesses();
    StopAHA2UserTask();
  end
  else if CurStep = ssPostInstall then
  begin
    ConfigureAHA2UserTask();
    if not RunScheduledTask('/Run /TN "' + AHA2UserTaskName + '"') then
      RaiseException('无法启动 AHA2 登录任务。');
    WaitForAHA2Health();
    InstallCommitted := True;
  end;
end;

procedure DeinitializeSetup();
begin
  { Only undo what this run actually did. Cancelling or closing the wizard before
    the install step leaves a running AHA2 entirely alone: stopping it there, or
    removing its login task, would break a working installation the user never
    asked us to touch. InstallStarted is what distinguishes "we began replacing
    files and must roll back" from "we never got that far". }
  if InstallStarted and (not InstallCommitted) then
  begin
    StopInstalledUserProcesses();
    if not UserTaskWasPresent then
      RemoveAHA2UserTask();
    if UserTaskWasPresent then
    begin
      RunScheduledTask('/Change /Enable /TN "' + AHA2UserTaskName + '"');
      if (not RunScheduledTask('/Run /TN "' + AHA2UserTaskName + '"')) and
        UserProcessWasRunning then
        StartInstalledUserProcess()
    end
    else if UserProcessWasRunning then
      StartInstalledUserProcess();
  end;
end;

function InitializeUninstall(): Boolean;
var
  RegisteredApp: String;
begin
  { Inno's uninstall log deletes the AppId's shared registry key and Start
    menu entries. Older appended logs can also delete shared Feishu files.
    Abort before log replay when the entry belongs to a different directory. }
  Result := not RegKeyExists(HKCU, AHA2UninstallKey);
  if not Result then
  begin
    if RegQueryStringValue(HKCU, AHA2UninstallKey, 'Inno Setup: App Path', RegisteredApp) and
      (RegisteredApp <> '') then
      Result := CompareText(AddBackslash(ExpandFileName(RegisteredApp)),
        AddBackslash(ExpandFileName(ExpandConstant('{app}')))) = 0;
  end;
  if not Result then
  begin
    Log('Skipped uninstall because the shared AHA2 uninstall entry cannot be attributed to this directory.');
    SuppressibleMsgBox('当前目录与 Windows 中登记的 AHA2 安装目录不一致。已停止卸载，以保留现有安装的注册表项、快捷方式和共享文件。',
      mbError, MB_OK, IDOK);
  end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usUninstall then
  begin
    RemoveAHA2UserTask();
    StopUninstallUserProcesses();
  end;
end;
