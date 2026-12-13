# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0
#
# install-addon.ps1: put VKS Terminal's add-on on a Supervisor, as a vSphere administrator, one of
# two ways; or show which way each Supervisor has, or take it off. It is install-addon for Windows:
# the same questions, checks and options, in PowerShell. A Supervisor has one way or the other,
# never both:
#   -EveryCluster  (the default) the VKS Terminal Supervisor Service, which turns the add-on on for
#                  every VKS cluster, except one labelled vks-terminal=disabled
#   -PerNamespace  the add-on's registration only; each vSphere Namespace then turns it on for its
#                  clusters labelled vks-terminal=enabled, with an AddonInstall (-Enable)
# It reads the Supervisor first, and changes nothing if the Supervisor has the other way. It asks
# before it changes anything, and for whatever it is not given.
#
#   irm https://github.com/b-team-hq/vks-terminal-vcfa/releases/latest/download/install-addon.ps1 | iex
#   & ([scriptblock]::Create((irm <that URL>))) -Status      # with options
#   .\install-addon.ps1 -Help                                # a copy on disk
#
# Needs Windows PowerShell 5.1 or PowerShell 7, in FullLanguage mode. It talks to vCenter, to the
# Supervisor, and to GitHub only to download this release's files. The password is read without
# echo, or from VSPHERE_PASSWORD, and stays in memory: never a file, never a command line. Every TLS
# connection is verified: vCenter by this machine's CAs, -Ca, or vCenter's own root CA once you have
# checked its fingerprint; the Supervisor by -Ca, this machine's CAs, or a CA in vCenter's CA list.
#
# Everything runs in the script block below, in its own scope: a cut-short download does not parse,
# so nothing runs, and piped to iex it leaves no variables or functions in your session.
try {
& {
[CmdletBinding(PositionalBinding = $false)]
param(
  [switch]$EveryCluster, [switch]$PerNamespace, [string[]]$Enable, [switch]$Status, [switch]$Remove,
  [string]$VCenter, [string]$User, [string]$Supervisor, [string]$Ca, [string]$Files, [string]$Registry, [switch]$Yes,
  [switch]$Help
)
Set-StrictMode -Version 1
$ErrorActionPreference = 'Stop'
# The release sets this to its version (release.yml); a copy from the repository reads ../VERSION.
$ReleaseVersion = ''
$VersionFile = '../VERSION'
$Me = 'install-addon'
$Product = 'VKS Terminal'
$Releases = 'https://github.com/b-team-hq/vks-terminal-vcfa/releases'

function Show-Usage {
  @'
usage: install-addon.ps1 [options] [-EveryCluster]
       install-addon.ps1 [options] -PerNamespace [-Enable NAMESPACE[,NAMESPACE...]]
       install-addon.ps1 [options] -Status | -Remove

  -EveryCluster           the VKS Terminal Supervisor Service: the add-on on every VKS cluster,
                          except one labelled vks-terminal=disabled (the default)
  -PerNamespace           the add-on's registration only: vSphere Namespaces turn it on
  -Enable NAMESPACE[,...] with -PerNamespace, turn it on in these vSphere Namespaces, for their
                          clusters labelled vks-terminal=enabled
  -Status                 show which way each Supervisor has
  -Remove                 take whichever way the Supervisor has off it

  -VCenter HOST           vCenter, e.g. vcenter.example.com (default: asked)
  -User USER              vSphere user (default: VSPHERE_USER, or asked); the password is
                          VSPHERE_PASSWORD, or asked
  -Supervisor NAME        the Supervisor, if vCenter has more than one (default: asked)
  -Ca FILE                the PEM CA that signs vCenter's certificate (default: this machine's CAs,
                          or vCenter's own root CA once you have checked its fingerprint)
  -Files DIR              supervisor-service.yaml or addonrepository.yaml from DIR (default: this
                          release's, checked against its SHA256SUMS)
  -Registry REGISTRY      a private registry with a copy of this release (see docs/air-gap.md), such
                          as registry.example.com: the Supervisor and the clusters fetch the add-on
                          catalog from REGISTRY/<path> instead of ghcr.io/<owner>/<path>
  -Yes                    answer yes to every question, except whether to trust a CA

Downloaded with irm, it takes options this way:
  & ([scriptblock]::Create((irm <URL>))) -Status
'@
}

# --- Common to VKS Terminal's PowerShell installers -----------------------------------------------
# Before it: $ReleaseVersion, $VersionFile (relative to the script), $Me, $Product, $Releases and
# the switch $Yes. Errors are thrown as "$Me: ..."; the caller prints them.
function Stop-Install([string]$Message) { throw "${Me}: $Message" }
function Write-Step([string]$Message) { Write-Host "==> $Message" }
function Write-Note([string]$Message) { Write-Host "    $Message" }
$SemVer = '^[0-9]+[.][0-9]+[.][0-9]+(-[0-9A-Za-z.-]+)?$'
$version = $ReleaseVersion
# {}.File: this script's file, or nothing when it came through irm
$scriptFile = {}.File
if (-not $version -and $scriptFile) {
  $f = Join-Path (Split-Path -Parent $scriptFile) $VersionFile
  if (Test-Path -LiteralPath $f) { $version = ([IO.File]::ReadAllText($f)).Trim() }
}
if ($version -and $version -notmatch $SemVer) { Stop-Install "unexpected version $version" }
if ($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage') {
  Stop-Install "needs PowerShell's FullLanguage mode; this session is in $($ExecutionContext.SessionState.LanguageMode)"
}
# Test-Terminal: whether questions can be asked (a console, not -NonInteractive or redirected input)
function Test-Terminal {
  try {
    if ([Console]::IsInputRedirected -or -not [Environment]::UserInteractive) { return $false }
    foreach ($a in [Environment]::GetCommandLineArgs()) { if ($a -match '^[-/]noni') { return $false } }
    return $true
  } catch { return $false }
}
# Read-Answer PROMPT INSTEAD [-Secret]: an answer typed on the console. INSTEAD says what a run
# without a console needs instead.
function Read-Answer([string]$Prompt, [string]$Instead, [switch]$Secret) {
  if (-not (Test-Terminal)) { Stop-Install "$Instead, or run this in a console" }
  if (-not $Secret) { return (Read-Host -Prompt $Prompt) }
  $s = Read-Host -Prompt $Prompt -AsSecureString
  $b = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($s)
  try { return [Runtime.InteropServices.Marshal]::PtrToStringBSTR($b) }
  finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($b) }
}
# Confirm-Answer QUESTION: whether the answer typed on the console is yes
function Confirm-Answer([string]$Question) {
  if (-not (Test-Terminal)) { Stop-Install "$Question Answer in a console." }
  return ((Read-Host -Prompt "$Question [y/N]") -match '^(y|yes)$')
}
# Confirm-Change QUESTION: Confirm-Answer, unless -Yes
function Confirm-Change([string]$Question) {
  if ($Yes) { return $true }
  if (-not (Test-Terminal)) { Stop-Install "$Question Answer in a console, or pass -Yes." }
  return (Confirm-Answer $Question)
}
# HTTPS with a certificate check of the caller's choice, for every request. A Trust's Mode is
# "system" (this machine's CAs), "roots" (Roots only, and the host's name), "pin" (only the
# certificate whose SHA-256 is Pin) or "any" (none: only to read a certificate, or a CA list that is
# checked before anything trusts it). Connections are not reused, so no request rides on another's
# check. Redirects are followed only when asked, and only to https. The type stays in the session:
# give it a new name with any change to this code.
if (-not ('VksInstall1.Http' -as [type])) {
  Add-Type -IgnoreWarnings -TypeDefinition @'
#pragma warning disable
using System;
using System.Collections.Generic;
using System.IO;
using System.Net;
using System.Net.Security;
using System.Security.Cryptography;
using System.Security.Cryptography.X509Certificates;
using System.Text;

namespace VksInstall1 {
  public class Trust {
    public string Mode;
    public X509Certificate2Collection Roots;
    public string Pin;
  }

  public class Reply {
    public int Status;
    public string Error;
    public byte[] Body;
    public WebHeaderCollection Headers;
    public X509Certificate2 Leaf;
    public X509Certificate2Collection Sent;
    public string Text { get { return Body == null ? "" : Encoding.UTF8.GetString(Body); } }
    public string Header(string name) { return Headers == null ? null : Headers[name]; }
  }

  public static class Http {
    static Http() {
      // Windows PowerShell may still offer TLS 1.0 only; where the system chooses, leave it.
      try {
        if (ServicePointManager.SecurityProtocol != 0)
          ServicePointManager.SecurityProtocol = ServicePointManager.SecurityProtocol | SecurityProtocolType.Tls12;
      } catch (Exception) { }
    }

    public static bool Same(byte[] a, byte[] b) {
      if (a == null || b == null || a.Length != b.Length) return false;
      for (int i = 0; i < a.Length; i++) if (a[i] != b[i]) return false;
      return true;
    }

    public static string Sha256(byte[] data, string separator) {
      using (SHA256 h = SHA256.Create()) {
        byte[] d = h.ComputeHash(data);
        StringBuilder s = new StringBuilder();
        for (int i = 0; i < d.Length; i++) { if (i > 0) s.Append(separator); s.Append(d[i].ToString("X2")); }
        return s.ToString();
      }
    }

    // Signer: the certificate in Roots that, alone, signs Leaf through Helpers (which confer no
    // trust), or null
    public static X509Certificate2 Signer(X509Certificate2Collection roots, X509Certificate2 leaf, X509Certificate2Collection helpers) {
      if (roots == null || leaf == null) return null;
      foreach (X509Certificate2 root in roots) {
        X509Chain c = new X509Chain();
        c.ChainPolicy.RevocationMode = X509RevocationMode.NoCheck;
        c.ChainPolicy.VerificationFlags = X509VerificationFlags.AllowUnknownCertificateAuthority;
        c.ChainPolicy.ExtraStore.Add(root);
        if (helpers != null) c.ChainPolicy.ExtraStore.AddRange(helpers);
        c.Build(leaf);
        int n = c.ChainElements.Count;
        if (n == 0 || !Same(c.ChainElements[n - 1].Certificate.RawData, root.RawData)) continue;
        bool ok = true;
        foreach (X509ChainStatus s in c.ChainStatus)
          if (s.Status != X509ChainStatusFlags.NoError && s.Status != X509ChainStatusFlags.UntrustedRoot) ok = false;
        if (ok) return root;
      }
      return null;
    }

    // Messages: an exception's message and its causes', each unless an earlier one says it already
    static string Messages(Exception x) {
      List<string> m = new List<string>();
      for (Exception e = x; e != null; e = e.InnerException) {
        bool said = false;
        foreach (string s in m) if (s.Contains(e.Message)) said = true;
        if (!said) m.Add(e.Message);
      }
      return string.Join(" ", m.ToArray());
    }

    static bool Check(Trust t, X509Certificate cert, X509Chain chain, SslPolicyErrors errors, Reply r) {
      if (cert == null) return false;
      X509Certificate2 leaf = new X509Certificate2(cert);
      X509Certificate2Collection sent = new X509Certificate2Collection();
      if (chain != null) {
        foreach (X509ChainElement e in chain.ChainElements) if (!Same(e.Certificate.RawData, leaf.RawData)) sent.Add(e.Certificate);
        foreach (X509Certificate2 x in chain.ChainPolicy.ExtraStore) if (!Same(x.RawData, leaf.RawData)) sent.Add(x);
      }
      r.Leaf = leaf;
      r.Sent = sent;
      switch (t.Mode) {
        case "any": return true;
        case "system": return errors == SslPolicyErrors.None;
        case "pin": return t.Pin != null && Sha256(leaf.RawData, "") == t.Pin;
        case "roots":
          if ((errors & (SslPolicyErrors.RemoteCertificateNameMismatch | SslPolicyErrors.RemoteCertificateNotAvailable)) != 0) return false;
          return Signer(t.Roots, leaf, sent) != null;
      }
      return false;
    }

    public static Reply Send(string method, string url, Trust trust, IDictionary<string, string> headers,
                             byte[] body, string contentType, int timeoutSeconds, long maxBytes, bool follow) {
      Reply r = new Reply();
      for (int hop = 0; ; hop++) {
        if (!url.StartsWith("https://", StringComparison.OrdinalIgnoreCase)) { r.Error = "not an https address: " + url; return r; }
        try {
          HttpWebRequest q = (HttpWebRequest)WebRequest.Create(url);
          q.Method = method;
          q.KeepAlive = false;
          q.AllowAutoRedirect = false;
          q.Timeout = timeoutSeconds * 1000;
          q.ReadWriteTimeout = timeoutSeconds * 1000;
          q.UserAgent = "vks-terminal-installer";
          Trust t = trust;
          Reply seen = r;
          q.ServerCertificateValidationCallback = delegate (object s, X509Certificate c, X509Chain ch, SslPolicyErrors e) {
            return Check(t, c, ch, e, seen);
          };
          if (headers != null)
            foreach (KeyValuePair<string, string> h in headers) {
              if (string.Equals(h.Key, "Accept", StringComparison.OrdinalIgnoreCase)) q.Accept = h.Value;
              else q.Headers[h.Key] = h.Value;
            }
          if (body != null) {
            q.ContentType = contentType;
            q.ContentLength = body.Length;
            using (Stream s = q.GetRequestStream()) s.Write(body, 0, body.Length);
          } else if (method != "GET" && method != "DELETE" && method != "HEAD") {
            q.ContentLength = 0;
          }
          HttpWebResponse p;
          try { p = (HttpWebResponse)q.GetResponse(); }
          catch (WebException w) {
            p = w.Response as HttpWebResponse;
            if (p == null) { r.Status = 0; r.Error = Messages(w); return r; }
          }
          using (p) {
            r.Status = (int)p.StatusCode;
            r.Headers = p.Headers;
            using (Stream s = p.GetResponseStream())
            using (MemoryStream m = new MemoryStream()) {
              byte[] buf = new byte[65536];
              int n;
              while ((n = s.Read(buf, 0, buf.Length)) > 0) {
                m.Write(buf, 0, n);
                if (maxBytes > 0 && m.Length > maxBytes) { r.Status = 0; r.Error = "the reply is larger than " + maxBytes + " bytes"; return r; }
              }
              r.Body = m.ToArray();
            }
            string location = p.Headers["Location"];
            if (follow && r.Status >= 300 && r.Status < 400 && location != null) {
              if (hop >= 5) { r.Status = 0; r.Error = "too many redirects"; return r; }
              url = new Uri(new Uri(url), location).AbsoluteUri;
              method = "GET";
              body = null;
              continue;
            }
          }
          return r;
        } catch (Exception x) {
          r.Status = 0;
          r.Error = Messages(x);
          return r;
        }
      }
    }
  }
}
'@
}
# New-Trust MODE [ROOTS] [PIN]: a certificate check for Invoke-Https (see above)
function New-Trust([string]$Mode, $Roots = $null, [string]$Pin = '') {
  $t = New-Object VksInstall1.Trust
  $t.Mode = $Mode
  if ($Roots) {
    $c = New-Object Security.Cryptography.X509Certificates.X509Certificate2Collection
    foreach ($r in $Roots) { [void]$c.Add($r) }
    $t.Roots = $c
  }
  $t.Pin = $Pin
  return $t
}
# Invoke-Https METHOD URL TRUST [HEADERS] [BODY] [CONTENT-TYPE]: the reply. Its Status is the HTTP
# status, or 0 with an Error for none; Text is its body.
function Invoke-Https([string]$Method, [string]$Url, $Trust, [hashtable]$Headers = @{}, $Body = $null,
                      [string]$ContentType = 'application/json', [int]$Timeout = 120, [long]$MaxBytes = 0, [switch]$Follow) {
  $h = New-Object 'System.Collections.Generic.Dictionary[string,string]'
  foreach ($k in $Headers.Keys) { $h[$k] = [string]$Headers[$k] }
  if ($Body -is [string]) { $Body = [Text.Encoding]::UTF8.GetBytes($Body) }
  return [VksInstall1.Http]::Send($Method, $Url, $Trust, $h, [byte[]]$Body, $ContentType, $Timeout, $MaxBytes, [bool]$Follow)
}
function Test-Ok($Reply) { return ($Reply.Status -ge 200 -and $Reply.Status -lt 300) }
# Get-ReplyError REPLY: why a call did not succeed, in one line
function Get-ReplyError($Reply) {
  if ($Reply.Status -eq 0) { return $Reply.Error }
  $why = $Reply.Text
  try { $j = ConvertFrom-Json $Reply.Text } catch { $j = $null }
  if ($j) {
    foreach ($w in @($(if ($j.messages) { @($j.messages)[0].default_message }), $j.message, $j.error_description, $j.error_type, $j.error)) {
      if ($w -is [string] -and $w) { $why = $w; break }
    }
  }
  $why = $why -replace '\p{Cc}+', ' '
  if ($why.Length -gt 300) { $why = $why.Substring(0, 300) }
  return "HTTP $($Reply.Status) $why"
}
# Get-ReleaseFile FILE: FILE's bytes from this version's GitHub release, checked against its SHA256SUMS
function Get-ReleaseFile([string]$File) {
  Write-Step "Downloading $File from $Product $version's GitHub release"
  $got = @{}
  foreach ($f in @($File, 'SHA256SUMS')) {
    $r = Invoke-Https GET "$Releases/download/v$version/$f" (New-Trust system) -Timeout 300 -MaxBytes 200MB -Follow
    if ($r.Status -ne 200) { Stop-Install "could not download $f from $Product $version's GitHub release ($(Get-ReplyError $r))" }
    $got[$f] = $r.Body
  }
  $want = ''
  foreach ($line in ([Text.Encoding]::UTF8.GetString($got['SHA256SUMS']) -split "`n")) {
    $p = @($line.Trim() -split '\s+')
    if ($p.Count -eq 2 -and ($p[1] -eq $File -or $p[1] -eq "*$File")) { $want = $p[0].ToUpperInvariant() }
  }
  if (-not $want -or $want -ne [VksInstall1.Http]::Sha256($got[$File], '')) { Stop-Install "$File does not match the release's SHA256SUMS" }
  return , $got[$File]
}
# ConvertFrom-Pem TEXT: the certificates in PEM TEXT
function ConvertFrom-Pem([string]$Text) {
  $certs = @()
  foreach ($m in [regex]::Matches($Text, '-----BEGIN CERTIFICATE-----([A-Za-z0-9+/=\s]+?)-----END CERTIFICATE-----')) {
    $der = [Convert]::FromBase64String(($m.Groups[1].Value -replace '\s', ''))
    $certs += New-Object Security.Cryptography.X509Certificates.X509Certificate2 (, $der)
  }
  return , $certs
}
# ConvertTo-Pem CERT: CERT as PEM text
function ConvertTo-Pem($Cert) {
  $b = [Convert]::ToBase64String($Cert.RawData)
  $lines = for ($i = 0; $i -lt $b.Length; $i += 64) { $b.Substring($i, [Math]::Min(64, $b.Length - $i)) }
  return "-----BEGIN CERTIFICATE-----`n$($lines -join "`n")`n-----END CERTIFICATE-----`n"
}
function Get-Fingerprint($Cert) { return [VksInstall1.Http]::Sha256($Cert.RawData, ':') }
# Read-CaFile FILE: the certificates in the PEM file FILE
function Read-CaFile([string]$File) {
  if (-not (Test-Path -LiteralPath $File -PathType Leaf)) { Stop-Install "-Ca ${File}: no such file" }
  $certs = ConvertFrom-Pem ([IO.File]::ReadAllText((Convert-Path -LiteralPath $File)))
  if ($certs.Count -eq 0) { Stop-Install "-Ca $File is not a PEM certificate file" }
  return , $certs
}
# Get-Certificates URL: the reply to an unverified request to URL, for its certificate (Leaf) and
# those the server sent with it (Sent)
function Get-Certificates([string]$Url) {
  $r = Invoke-Https GET $Url (New-Trust any) -Timeout 30
  if (-not $r.Leaf) { Stop-Install "could not connect to $Url, or read its certificate ($($r.Error))" }
  return $r
}
# Confirm-Trust CERT WHAT HOST QUESTION: whether to trust CERT, asked with its name and SHA-256
# fingerprint. What is shown is what is trusted.
function Confirm-Trust($Cert, [string]$What, [string]$HostName, [string]$Question) {
  $fp = Get-Fingerprint $Cert
  if (-not (Test-Terminal)) {
    Stop-Install "$What's root CA is $($Cert.Subject), SHA-256 fingerprint $fp. Once you have checked that, pass the CA with -Ca FILE, or answer in a console."
  }
  Write-Host "$What's certificate is signed by this root CA:"
  Write-Host "  $($Cert.Subject)"
  Write-Host "  SHA-256 fingerprint $fp"
  Write-Host "Check the fingerprint against the CA your browser shows for $HostName, or ask whoever runs your CA."
  if (-not (Confirm-Answer $Question)) { Stop-Install 'CA not trusted: pass it with -Ca FILE' }
}
# Test-TokenOk TOKEN: whether a token from a reply is safe to put in a header
function Test-TokenOk([string]$Token) { return ($Token -match '^[A-Za-z0-9._~+/=-]+$') }
# Wait-Until TRIES SECONDS SCRIPT: run SCRIPT until it returns true, at most TRIES times
function Wait-Until([int]$Tries, [int]$Seconds, [scriptblock]$Script) {
  for ($i = 1; $i -le $Tries; $i++) {
    if (& $Script) { return $true }
    if ($i -lt $Tries) { Start-Sleep -Seconds $Seconds }
  }
  return $false
}
# --- End of the common part -----------------------------------------------------------------------

# --- Options --------------------------------------------------------------------------------------
if ($Help) { Show-Usage; return }
$modes = @()
if ($EveryCluster) { $modes += 'every-cluster' }
if ($PerNamespace) { $modes += 'per-namespace' }
if ($Status) { $modes += 'status' }
if ($Remove) { $modes += 'remove' }
if ($modes.Count -gt 1) { Stop-Install 'one of -EveryCluster, -PerNamespace, -Status, -Remove' }
# Through -File, NS,NS arrives as one string
$enables = @($Enable | ForEach-Object { $_ -split ',' } | Where-Object { $_ })
if ($modes.Count -eq 1) {
  $mode = $modes[0]
} else {
  $mode = 'every-cluster'
  if ($enables.Count -eq 0) { Write-Step "Installing the add-on for every cluster, the quickstart's way (-PerNamespace is the other way; -Help lists every option)" }
}
if ($enables.Count -gt 0 -and $mode -ne 'per-namespace') { Stop-Install '-Enable goes with -PerNamespace' }
foreach ($n in $enables) {
  if ($n -cnotmatch '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$') { Stop-Install "not a vSphere Namespace name: $n" }
}
$vc = $VCenter
if (-not $vc) { $vc = Read-Answer "vCenter's address (e.g. vcenter.example.com)" 'pass -VCenter HOST' }
$vc = (($vc -replace '\s', '') -replace '^https://', '') -replace '/$', ''
if ($vc -notmatch '^[A-Za-z0-9.-]+(:[0-9]+)?$') { Stop-Install "vCenter's address must be a host name, e.g. vcenter.example.com" }
$vcHost = ($vc -split ':')[0]
$caCerts = $null
if ($Ca) { $caCerts = Read-CaFile $Ca }
$userName = $User
if (-not $userName) { $userName = $env:VSPHERE_USER }
if (-not $userName) { $userName = Read-Answer 'vSphere user (e.g. administrator@vsphere.local)' 'pass -User USER' }
if ($userName -notmatch '^[^:\s\p{Cc}]+$') { Stop-Install 'unexpected characters in the user name' }

# What a run holds: vCenter's session, the Supervisor's, and what it learns about the Supervisor
$run = @{ password = ''; session = ''; svToken = '' }

# --- The file to install: from -Files DIR, or this release's --------------------------------------
switch ($mode) {
  'every-cluster' { $file = 'supervisor-service.yaml' }
  'per-namespace' { $file = 'addonrepository.yaml' }
  default { $file = '' }
}
$fileBytes = $null
if ($file -and $Files) {
  $f = Join-Path $Files $file
  if (-not (Test-Path -LiteralPath $f -PathType Leaf)) { Stop-Install "cannot read $f" }
  $fileBytes = [IO.File]::ReadAllBytes((Convert-Path -LiteralPath $f))
} elseif ($file) {
  if (-not $version) { Stop-Install 'which release? Use the install-addon.ps1 of a GitHub release, or pass -Files DIR' }
  $fileBytes = Get-ReleaseFile $file
}
# With -Registry, the catalog's address on the private registry: the same path, without ghcr.io and
# its owner. Its tag (stable) is the one the air-gap steps push the catalog to.
$registryHost = $Registry -replace '/$', ''
if ($registryHost -and $registryHost -cnotmatch '^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)*$') {
  Stop-Install '-Registry must look like registry.example.com[:port][/path], in lower case'
}
if ($file -and $registryHost) {
  $text = [Text.Encoding]::UTF8.GetString($fileBytes) -creplace 'ghcr[.]io/[a-z0-9]([-a-z0-9]*[a-z0-9])?/', "$registryHost/"
  if (-not $text.Contains("$registryHost/vks-terminal/catalog:")) { Stop-Install "$file names no add-on catalog to fetch from $registryHost" }
  $fileBytes = (New-Object Text.UTF8Encoding $false).GetBytes($text)
  Write-Step "The add-on catalog: $registryHost/vks-terminal/catalog"
}

# --- Trust: -Ca, this machine's CAs, or the root CA in vCenter's own CA list ----------------------
# Get-VCenterRoots TRUST: the CA certificates in vCenter's CA list (certs/download.zip, which needs
# no login), fetched with TRUST: unverified before vCenter is trusted, as the question that follows
# is the check
function Get-VCenterRoots($Trust) {
  $r = Invoke-Https GET "https://$vc/certs/download.zip" $Trust -Timeout 60 -MaxBytes 1000000
  if ($r.Status -ne 200) { Stop-Install "could not download vCenter's CA list (https://$vc/certs/download.zip): $(Get-ReplyError $r)" }
  Add-Type -AssemblyName System.IO.Compression
  $certs = @()
  $zip = New-Object IO.Compression.ZipArchive (New-Object IO.MemoryStream (, $r.Body))
  try {
    foreach ($e in $zip.Entries) {
      if ($e.FullName -notmatch '^certs/lin/[^/]+\.0$') { continue }
      $reader = New-Object IO.StreamReader ($e.Open())
      try { $certs += ConvertFrom-Pem $reader.ReadToEnd() } finally { $reader.Dispose() }
    }
  } finally { $zip.Dispose() }
  if ($certs.Count -eq 0) { Stop-Install "vCenter's CA list has no CA certificates" }
  return , $certs
}
if ($caCerts) {
  $vcTrust = New-Trust roots $caCerts
} else {
  $vcTrust = New-Trust system
  $r = Invoke-Https GET "https://$vc/" $vcTrust -Timeout 30
  if ($r.Status -eq 0) {
    $seen = Get-Certificates "https://$vc/"
    $root = [VksInstall1.Http]::Signer((New-Trust roots (Get-VCenterRoots (New-Trust any))).Roots, $seen.Leaf, $seen.Sent)
    if (-not $root) { Stop-Install "this machine does not trust vCenter's certificate, and no CA in vCenter's CA list signs it: pass the CA with -Ca FILE" }
    Confirm-Trust $root vCenter $vcHost 'Trust this CA for vCenter and the Supervisor?'
    $caCerts = @($root)
    $vcTrust = New-Trust roots $caCerts
  }
}
$r = Invoke-Https GET "https://$vc/" $vcTrust -Timeout 30
if ($r.Status -eq 0) { Stop-Install "vCenter's certificate does not verify$(if ($Ca) { " with the CA in $Ca" }) ($($r.Error))" }

# --- vCenter's and the Supervisor's APIs ----------------------------------------------------------
function ConvertTo-JsonText($Value) { return (ConvertTo-Json -InputObject $Value -Depth 20 -Compress) }
function Get-BasicAuth { return 'Basic ' + [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes("${userName}:$($run.password)")) }
$nm = '/vcenter/namespace-management'
$addons = '/apis/addons.kubernetes.vmware.com/v1alpha1'
$public = 'vmware-system-vks-public'
# Invoke-Api METHOD PATH [BODY]: vCenter's REST API, in the session; the reply
function Invoke-Api([string]$Method, [string]$Path, $Body = $null) {
  $r = Invoke-Https $Method "https://$vc/api$Path" $vcTrust @{ 'vmware-api-session-id' = $run.session; Accept = 'application/json' } $Body
  if ($r.Status -eq 0) { Stop-Install "could not reach vCenter at ${vc}: $($r.Error)" }
  return $r
}
# Get-Api PATH: an object from vCenter's REST API, or the run ends
function Get-Api([string]$Path) {
  $r = Invoke-Api GET $Path
  if (-not (Test-Ok $r)) { Stop-Install "GET ${Path}: $(Get-ReplyError $r)" }
  return (ConvertFrom-Json $r.Text)
}
# Test-Found REPLY: whether a GET found what it asked for. A 404 is no; other errors end the run.
function Test-Found($Reply, [string]$What) {
  if (Test-Ok $Reply) { return $true }
  if ($Reply.Status -eq 404) { return $false }
  Stop-Install "${What}: $(Get-ReplyError $Reply)"
}
# Invoke-Kube METHOD PATH [BODY] [CONTENT-TYPE]: the Supervisor's Kubernetes API, in the session
function Invoke-Kube([string]$Method, [string]$Path, $Body = $null, [string]$ContentType = 'application/json') {
  $r = Invoke-Https $Method "https://$($run.sv)$Path" $run.svTrust @{ Authorization = "Bearer $($run.svToken)"; Accept = 'application/json' } $Body $ContentType -Timeout 60
  if ($r.Status -eq 0) { Stop-Install "could not reach the Supervisor at $($run.sv): $($r.Error)" }
  return $r
}
# Get-Kube PATH: an object from the Supervisor's Kubernetes API, or nothing for a 404; other errors
# end the run
function Get-Kube([string]$Path) {
  $r = Invoke-Kube GET $Path
  if ($r.Status -eq 404) { return $null }
  if (-not (Test-Ok $r)) { Stop-Install "GET ${Path}: $(Get-ReplyError $r)" }
  return (ConvertFrom-Json $r.Text)
}

# --- Log in to vCenter ----------------------------------------------------------------------------
function Connect-VCenter {
  $run.password = [string]$env:VSPHERE_PASSWORD
  if (-not $run.password) { $run.password = Read-Answer "Password for $userName (hidden)" 'set VSPHERE_PASSWORD' -Secret }
  if (-not $run.password) { Stop-Install 'no password' }
  $r = Invoke-Https POST "https://$vc/api/session" $vcTrust @{ Authorization = (Get-BasicAuth); Accept = 'application/json' }
  if ($r.Status -eq 0) { Stop-Install "could not reach vCenter at ${vc}: $($r.Error)" }
  if (-not (Test-Ok $r)) { Stop-Install "vCenter did not accept the login ($(Get-ReplyError $r))" }
  try { $s = [string](ConvertFrom-Json $r.Text) } catch { $s = '' }
  if (-not (Test-TokenOk $s)) { Stop-Install "no session in vCenter's reply" }
  $run.session = $s
}
function Disconnect-VCenter {
  if ($run.session) { [void](Invoke-Https DELETE "https://$vc/api/session" $vcTrust @{ 'vmware-api-session-id' = $run.session } -Timeout 30) }
  $run.session = ''; $run.password = ''; $run.svToken = ''
}

# --- The Supervisor -------------------------------------------------------------------------------
# Connect-Supervisor SUP: the Supervisor's address, trust and session, in $run
function Connect-Supervisor($Sup) {
  $sv = $Sup.endpoint
  if ($sv -notmatch '^[A-Za-z0-9.-]+$') { Stop-Install "vCenter gives no address for Supervisor $($Sup.name)" }
  $run.sv = $sv
  $trust = $null
  foreach ($t in @($(if ($caCerts) { New-Trust roots $caCerts }), (New-Trust system))) {
    if ($t -and (Invoke-Https GET "https://$sv/" $t -Timeout 30).Status -ne 0) { $trust = $t; break }
  }
  if (-not $trust) {
    # The CA in vCenter's CA list that signs it: vCenter is trusted by now.
    $seen = Get-Certificates "https://$sv/"
    $root = [VksInstall1.Http]::Signer((New-Trust roots (Get-VCenterRoots $vcTrust)).Roots, $seen.Leaf, $seen.Sent)
    if (-not $root) { Stop-Install "no CA in vCenter's CA list signs the certificate of Supervisor $($Sup.name) ($sv): pass the CA with -Ca FILE" }
    $trust = New-Trust roots @($root)
    if ((Invoke-Https GET "https://$sv/" $trust -Timeout 30).Status -eq 0) { Stop-Install "the certificate of Supervisor $($Sup.name) ($sv) does not verify with vCenter's CA" }
  }
  $run.svTrust = $trust
  $r = Invoke-Https POST "https://$sv/wcp/login" $trust @{ Authorization = (Get-BasicAuth); Accept = 'application/json' } -Timeout 60
  if ($r.Status -ne 200) { Stop-Install "Supervisor $($Sup.name) did not accept the login ($(Get-ReplyError $r))" }
  try { $token = [string](ConvertFrom-Json $r.Text).session_id } catch { $token = '' }
  if (-not (Test-TokenOk $token)) { Stop-Install "no session in the reply of Supervisor $($Sup.name)" }
  $run.svToken = $token
}

# Get-State SUP: what Supervisor SUP has of either way, in $run:
#   service   the Supervisor Service, as its name, version and status (every cluster), or nothing
#   regs      the add-on's AddonRepositories in vmware-system-vks-public (per vSphere Namespace)
#   aris      their AddonRepositoryInstalls
#   installs  the add-on's AddonInstalls outside the service's own namespace, as NAMESPACE/NAME
function Get-State($Sup) {
  $run.service = @()
  foreach ($s in (Get-Api "$nm/supervisors/$($Sup.id)/supervisor-services").supervisor_services) {
    if ([string]$s.supervisor_service -clike 'vks-terminal.*') {
      $run.service = @([string]$s.supervisor_service, $(if ($s.current_version) { [string]$s.current_version } else { '-' }),
        $(if ($s.config_status) { [string]$s.config_status } else { '-' }))
      break
    }
  }
  $r = Invoke-Kube GET "$addons/namespaces/$public/addonrepositories"
  if (-not (Test-Ok $r)) { Stop-Install "cannot read the add-on registrations of Supervisor $($Sup.name): this needs a vSphere administrator ($(Get-ReplyError $r))" }
  $run.regs = @()
  foreach ($o in (ConvertFrom-Json $r.Text).items) {
    $offerings = [string]$o.metadata.annotations.'addons.kubernetes.vmware.com/package-offerings'
    if ([string]$o.metadata.labels.'app.kubernetes.io/name' -ceq 'vks-terminal' -or $offerings -cmatch '"vks-terminal[.]') { $run.regs += [string]$o.metadata.name }
  }
  $run.aris = @()
  foreach ($o in (Get-Kube "$addons/namespaces/$public/addonrepositoryinstalls").items) {
    if ($run.regs -ccontains [string]$o.spec.addonRepositoryRef.name) { $run.aris += [string]$o.metadata.name }
  }
  $run.installs = @()
  foreach ($o in (Get-Kube "$addons/addoninstalls").items) {
    if ([string]$o.spec.addonRef.name -ceq 'vks-terminal' -and -not ([string]$o.metadata.namespace).StartsWith('svc-vks-terminal')) {
      $run.installs += "$($o.metadata.namespace)/$($o.metadata.name)"
    }
  }
}
function Get-Summary {
  $reg = 'none'; if ($run.regs.Count) { $reg = $run.regs -join ', ' }
  $ins = 'none'; if ($run.installs.Count) { $ins = $run.installs -join ', ' }
  return "registration $reg; AddonInstalls: $ins"
}
# Compare-Version A B: below 0 if version A comes before version B, by semantic versioning
# (1.2.3-rc.1 before 1.2.3); 0 if neither does
function Compare-Version([string]$A, [string]$B) {
  $x = ($A -split '\+')[0] -split '-', 2
  $y = ($B -split '\+')[0] -split '-', 2
  $c = Compare-Identifiers @($x[0] -split '\.') @($y[0] -split '\.')
  if ($c -ne 0) { return $c }
  if ($x.Count -lt 2 -and $y.Count -lt 2) { return 0 }
  if ($x.Count -lt 2) { return 1 }    # without a pre-release comes after with one
  if ($y.Count -lt 2) { return -1 }
  return (Compare-Identifiers @($x[1] -split '\.') @($y[1] -split '\.'))
}
# Compare-Identifiers A B: the order of two lists of version identifiers, item by item; a number
# comes before text, and a shorter list first
function Compare-Identifiers([string[]]$A, [string[]]$B) {
  for ($k = 0; $k -lt [Math]::Min($A.Count, $B.Count); $k++) {
    $an = $A[$k] -match '^[0-9]+$'; $bn = $B[$k] -match '^[0-9]+$'
    if ($an -and $bn) { $c = ([decimal]($A[$k])).CompareTo([decimal]($B[$k])) }
    elseif ($an) { $c = -1 } elseif ($bn) { $c = 1 }
    else { $c = [string]::CompareOrdinal($A[$k], $B[$k]) }
    if ($c -ne 0) { return [Math]::Sign($c) }
  }
  return $A.Count.CompareTo($B.Count)
}

# --- Every cluster: the Supervisor Service --------------------------------------------------------
# Get-PackageRef TEXT: refName and spec.version of the Package in a Supervisor Service file
function Get-PackageRef([string]$Text) {
  $p = $false; $ref = ''; $ver = ''
  foreach ($l in ($Text -split "`r?`n")) {
    if ($l -ceq 'kind: Package') { $p = $true }
    if ($p -and -not $ref -and $l -match '^  refName:\s*(\S+)') { $ref = $Matches[1] }
    if ($p -and -not $ver -and $l -match '^  version:\s*(\S+)') { $ver = $Matches[1] }
  }
  return @($ref.Trim('"', "'"), $ver.Trim('"', "'"))
}
function Install-EveryCluster($Sup) {
  $name = $Sup.name
  if ($run.regs.Count -or $run.installs.Count) {
    Stop-Install "Supervisor $name has the per-vSphere-Namespace way ($(Get-Summary)), and a Supervisor has one way only. Changed nothing: keep it, or take it off first with -Remove."
  }
  $svc, $ver = Get-PackageRef ([Text.Encoding]::UTF8.GetString($fileBytes))
  if ($svc -cnotmatch '^vks-terminal[.][a-z0-9.-]+$' -or $ver -notmatch $SemVer) { Stop-Install "supervisor-service.yaml is not VKS Terminal's Supervisor Service" }
  $cur = ''; $curVer = ''; $curStatus = ''
  if ($run.service.Count) { $cur, $curVer, $curStatus = $run.service }
  if ($cur -ceq $svc -and $curVer -ceq $ver) {
    if ($curStatus -eq 'ERROR') {
      Stop-Install "Supervisor $name has $svc $ver in ERROR; the vSphere Client says why (Supervisor Management > Services). Take it off with -Remove, then install it again."
    }
    Write-Step "Supervisor $name has $svc $ver already ($curStatus)"
    return
  }
  if ($cur -and $cur -cne $svc) { Stop-Install "Supervisor $name has another VKS Terminal Supervisor Service, ${cur}: take it off first with -Remove" }
  # vCenter refuses to move a service to an older version, but only once it has that version.
  if ($cur -and (Compare-Version $ver $curVer) -lt 0) { Stop-Install "Supervisor $name has $svc $curVer, newer than this release's $ver. Changed nothing." }
  Write-Note "VKS Terminal's Supervisor Service is not signed: vCenter installs it as unverified. It holds no container images, only the add-on's registration and one AddonInstall."
  if ($cur) { $q = "Upgrade $svc on Supervisor $name from $curVer to $ver, as unverified?" }
  else { $q = "Install $svc $ver on Supervisor $name, as unverified?" }
  if (-not (Confirm-Change $q)) { Stop-Install 'Changed nothing.' }
  Add-Catalog $svc $ver
  $path = "$nm/supervisors/$($Sup.id)/supervisor-services"
  if ($cur) {
    $r = Send-ServiceChange PUT "$path/$svc" (ConvertTo-JsonText ([ordered]@{ version = $ver; accept_unverified_service = $true })) 'the new version'
    if (-not (Test-Ok $r)) { Stop-Install "vCenter did not upgrade ${svc}: $(Get-ReplyError $r)" }
  } else {
    $r = Send-ServiceChange POST $path (ConvertTo-JsonText ([ordered]@{ supervisor_service = $svc; version = $ver; accept_unverified_service = $true })) $svc
    if (-not (Test-Ok $r)) { Stop-Install "vCenter did not install ${svc}: $(Get-ReplyError $r)" }
  }
  $run.state = ''; $run.notes = ''
  if (-not (Wait-Until 60 10 { Test-Configured $Sup.id $svc })) {
    Stop-Install "$svc on Supervisor $name is $(if ($run.state) { $run.state } else { 'not configured' }) after 10 minutes$(if ($run.notes) { ": $($run.notes)" })"
  }
  Write-Step "Supervisor $name has $svc $ver. VKS reads the add-on's catalog within minutes; then every VKS cluster gets the add-on, except one labelled vks-terminal=disabled."
}
# Add-Catalog SERVICE VERSION: the service, and this version of it, in vCenter's catalog and active
# (a -Remove cut short leaves them deactivated)
function Add-Catalog([string]$Svc, [string]$Ver) {
  $c = "$nm/supervisor-services/$Svc"
  $content = [Convert]::ToBase64String($fileBytes)
  if (-not (Test-Found (Invoke-Api GET $c) "GET $c")) {
    Write-Step "Adding $Svc $Ver to vCenter's Supervisor Services"
    $r = Invoke-Api POST "$nm/supervisor-services" (ConvertTo-JsonText @{ carvel_spec = @{ version_spec = @{ content = $content } } })
    if (-not (Test-Ok $r)) { Stop-Install "vCenter did not take $Svc ${Ver}: $(Get-ReplyError $r)" }
    return
  }
  Enable-CatalogEntry $c
  if (Test-Found (Invoke-Api GET "$c/versions/$Ver") "GET $c/versions/$Ver") {
    Enable-CatalogEntry "$c/versions/$Ver"
  } else {
    Write-Step "Adding $Svc $Ver to vCenter's Supervisor Services"
    $r = Invoke-Api POST "$c/versions" (ConvertTo-JsonText @{ carvel_spec = @{ content = $content } })
    if (-not (Test-Ok $r)) { Stop-Install "vCenter did not take $Svc ${Ver}: $(Get-ReplyError $r)" }
  }
}
# Enable-CatalogEntry PATH: activates the service, or version, at PATH in vCenter's catalog, if it
# is deactivated
function Enable-CatalogEntry([string]$Path) {
  if ([string](Get-Api $Path).state -eq 'DEACTIVATED') {
    $r = Invoke-Api PATCH "$($Path)?action=activate"
    if (-not (Test-Ok $r)) { Stop-Install "vCenter did not activate $($Path.Substring("$nm/supervisor-services/".Length)): $(Get-ReplyError $r)" }
  }
}
# Send-ServiceChange METHOD PATH BODY WHAT: a change to the service on the Supervisor; a version
# just added may not have its signature check recorded yet, so that is retried
function Send-ServiceChange([string]$Method, [string]$Path, [string]$Body, [string]$What) {
  for ($try = 1; ; $try++) {
    $r = Invoke-Api $Method $Path $Body
    if ((Test-Ok $r) -or $try -ge 9 -or $r.Text -notmatch 'signature verification') { return $r }
    Write-Note "vCenter is still checking $What (try $try); waiting 20 s"
    Start-Sleep -Seconds 20
  }
}
# Test-Configured ID SERVICE: whether the service is configured on the Supervisor (its state in $run)
function Test-Configured([string]$Id, [string]$Svc) {
  $s = $null
  $r = Invoke-Api GET "$nm/supervisors/$Id/supervisor-services/$Svc"
  if (Test-Ok $r) { try { $s = ConvertFrom-Json $r.Text } catch { $s = $null } }
  $run.state = [string]$s.config_status
  $run.notes = (@($s.messages) | Where-Object { $_ } | ForEach-Object { [string]$_.default_message }) -join '; '
  if ($run.state -eq 'ERROR') { Stop-Install "$Svc is in ERROR on the Supervisor$(if ($run.notes) { ": $($run.notes)" })" }
  return ($run.state -eq 'CONFIGURED')
}

# --- Per vSphere Namespace: the registration, and an AddonInstall for each -Enable ----------------
function Install-PerNamespace($Sup) {
  $name = $Sup.name
  if ($run.service.Count) {
    Stop-Install "Supervisor $name has the Supervisor Service $($run.service[0]), and a Supervisor has one way only. Changed nothing: keep it (a cluster labelled vks-terminal=disabled is left out), or take it off first with -Remove."
  }
  $new = @()
  foreach ($ns in $enables) {
    if ($null -eq (Get-Kube "/api/v1/namespaces/$ns")) { Stop-Install "Supervisor $name has no vSphere Namespace $ns. Changed nothing." }
    if (-not @($run.installs | Where-Object { $_ -clike "$ns/*" }).Count) { $new += $ns }
  }
  $register = (-not $run.regs.Count -or -not $run.aris.Count)
  $docs = @()
  if ($register) {
    # addonrepository.yaml: an AddonRepository and its AddonRepositoryInstall, one document each
    foreach ($doc in ([Text.Encoding]::UTF8.GetString($fileBytes) -split '(?m)^---\r?$')) {
      if ($doc -notmatch '\S') { continue }
      $kind = ''; $obj = ''; $objNs = ''; $meta = $false
      foreach ($l in ($doc -split "`r?`n")) {
        if ($l -match '^kind:\s*(\S+)') { $kind = $Matches[1] }
        if ($l -match '^metadata:') { $meta = $true; continue }
        if ($l -match '^[^ ]') { $meta = $false }
        if ($meta -and $l -match '^  name:\s*(\S+)') { $obj = $Matches[1] }
        if ($meta -and $l -match '^  namespace:\s*(\S+)') { $objNs = $Matches[1] }
      }
      if ($kind -cnotin 'AddonRepository', 'AddonRepositoryInstall') { Stop-Install "unexpected kind $kind in addonrepository.yaml" }
      if ($objNs -cne $public -or $obj -cnotmatch '^[a-z0-9.-]+$') { Stop-Install "unexpected $kind $obj in $objNs, in addonrepository.yaml" }
      # A run cut short may have made the registration and not its AddonRepositoryInstall.
      if ($kind -ceq 'AddonRepository' -and $run.regs.Count -and $run.regs -cnotcontains $obj) {
        Stop-Install "Supervisor $name has another registration of the add-on, $($run.regs -join ', '), without its AddonRepositoryInstall. Changed nothing: take it off with -Remove, then run this again."
      }
      $docs += , @($kind, $obj, $doc)
    }
  }
  if (-not $register -and $new.Count -eq 0) {
    Write-Step "Supervisor $name has the add-on's registration ($($run.regs -join ', '))$(if ($enables.Count) { ", and AddonInstalls in $($enables -join ' ')," }) already"
    return
  }
  if ($register -and $new.Count) { $q = "Register the add-on on Supervisor $name, and add its AddonInstall in $($new -join ' ')?" }
  elseif ($register) { $q = "Register the add-on on Supervisor ${name}?" }
  else { $q = "Add the add-on's AddonInstall in $($new -join ' '), on Supervisor ${name}?" }
  if (-not (Confirm-Change $q)) { Stop-Install 'Changed nothing.' }
  foreach ($d in $docs) {
    $kind, $obj, $body = $d
    if ($kind -ceq 'AddonRepository') { $plural = 'addonrepositories' } else { $plural = 'addonrepositoryinstalls' }
    if ($null -ne (Get-Kube "$addons/namespaces/$public/$plural/$obj")) {
      Write-Note "$kind $obj is there already"
    } else {
      Write-Step "Creating $kind $obj in $public"
      $r = Invoke-Kube POST "$addons/namespaces/$public/$plural" $body 'application/yaml'
      if (-not (Test-Ok $r)) { Stop-Install "could not create $kind ${obj}: $(Get-ReplyError $r)" }
    }
  }
  if ($register -and $new.Count) {
    # An AddonInstall gives a cluster the newest release VKS lists at that moment, until the
    # cluster's next Kubernetes upgrade, and VKS lists a new registration's releases one by one.
    # So the AddonInstalls go in once VKS lists this version's release.
    $run.release = ''
    if ($version -and [Text.Encoding]::UTF8.GetString($fileBytes) -cmatch '"(vks-terminal[.][^"]*)"') { $run.release = "$($Matches[1]).$version" }
    $what = 'a release of the add-on'
    if ($run.release) { $what = $run.release }
    Write-Step "Waiting until VKS lists $what (it reads the catalog within minutes)"
    if (-not (Wait-Until 60 10 { Test-Listed })) {
      Stop-Install "VKS lists no $what after 10 minutes. The registration is in place, without AddonInstalls: run this again later."
    }
  }
  foreach ($ns in $new) {
    # The same AddonInstall as vsphere-namespace/addoninstall.yaml.
    Write-Step "Turning the add-on on in vSphere Namespace $ns, for its clusters labelled vks-terminal=enabled"
    $install = [ordered]@{
      apiVersion = 'addons.kubernetes.vmware.com/v1alpha1'; kind = 'AddonInstall'
      metadata   = [ordered]@{ name = 'vks-terminal'; namespace = $ns; labels = @{ 'app.kubernetes.io/name' = 'vks-terminal' } }
      spec       = [ordered]@{
        addonRef = [ordered]@{ name = 'vks-terminal'; namespace = $public }
        crossNamespaceSelection = 'Blocked'; stopMatchingBehavior = 'Delete'
        clusters = @(@{ selector = @{ matchLabels = @{ 'vks-terminal' = 'enabled' } } })
      }
    }
    $r = Invoke-Kube POST "$addons/namespaces/$ns/addoninstalls" (ConvertTo-JsonText $install)
    if (-not (Test-Ok $r)) { Stop-Install "could not create the AddonInstall in ${ns}: $(Get-ReplyError $r)" }
  }
  Write-Step "Supervisor $name offers the add-on. Turn it on per vSphere Namespace with -PerNamespace -Enable NAMESPACE, and per cluster with: kubectl label cluster CLUSTER vks-terminal=enabled"
}
# Test-Listed: whether VKS lists the release in $run (or, without one, any release of the add-on)
function Test-Listed {
  $r = Invoke-Kube GET "$addons/namespaces/$public/addonreleases"
  if (-not (Test-Ok $r)) { return $false }
  foreach ($o in (ConvertFrom-Json $r.Text).items) {
    if ([string]$o.spec.addonRef.name -ceq 'vks-terminal' -and (-not $run.release -or [string]$o.metadata.name -ceq $run.release)) { return $true }
  }
  return $false
}

# --- Remove whichever way the Supervisor has ------------------------------------------------------
function Remove-Way($Sup) {
  $run.removed = $false
  if (-not $run.service.Count -and -not $run.regs.Count -and -not $run.installs.Count) {
    Write-Step "Supervisor $($Sup.name) has neither way: nothing to remove"
  }
  if ($run.service.Count) { Remove-SupervisorService $Sup }
  if ($run.regs.Count -or $run.installs.Count) { Remove-Registration $Sup }
}
function Remove-SupervisorService($Sup) {
  $name = $Sup.name
  $svc = $run.service[0]; $ver = $run.service[1]
  $other = ($run.regs.Count -or $run.installs.Count)
  $where = 'every cluster'
  if ($other) { $where = "every cluster that no vSphere Namespace's AddonInstall selects" }
  if (-not (Confirm-Change "Take the Supervisor Service $svc $ver off Supervisor ${name}? The add-on comes off $where.")) {
    if (-not $other) { Stop-Install 'Changed nothing.' }
    Write-Note "Kept $svc"
    return
  }
  $path = "$nm/supervisors/$($Sup.id)/supervisor-services/$svc"
  $r = Invoke-Api DELETE $path
  if (-not (Test-Ok $r)) { Stop-Install "vCenter did not remove ${svc}: $(Get-ReplyError $r)" }
  if (-not (Wait-Until 60 10 { -not (Test-Found (Invoke-Api GET $path) "GET $path") })) { Stop-Install "$svc is still on Supervisor $name after 10 minutes" }
  $run.removed = $true
  Write-Step "Removed $svc from Supervisor $name"
  # vCenter's catalog keeps the service while another Supervisor has it.
  foreach ($s in (Get-Api "$nm/supervisors/summaries").items) {
    foreach ($x in (Get-Api "$nm/supervisors/$($s.supervisor)/supervisor-services").supervisor_services) {
      if ([string]$x.supervisor_service -ceq $svc) { return }
    }
  }
  $c = "$nm/supervisor-services/$svc"
  $versions = Get-Api "$c/versions"
  foreach ($v in $versions) {
    [void](Invoke-Api PATCH "$c/versions/$($v.version)?action=deactivate")
    [void](Invoke-Api DELETE "$c/versions/$($v.version)")
  }
  [void](Invoke-Api PATCH "$($c)?action=deactivate")
  if (Test-Ok (Invoke-Api DELETE $c)) { Write-Step "Removed $svc from vCenter's Supervisor Services" }
  else { Write-Warning "vCenter kept $svc in its Supervisor Services; the vSphere Client can remove it" }
}
function Remove-Registration($Sup) {
  Write-Host "Supervisor $($Sup.name) has the per-vSphere-Namespace way: $(Get-Summary)."
  if (-not (Confirm-Change "Delete these? Each AddonInstall takes the add-on off its vSphere Namespace's clusters.")) {
    Stop-Install "Changed nothing$(if ($run.removed) { ' more' })."
  }
  foreach ($one in $run.installs) {
    $ns, $obj = $one -split '/', 2
    Remove-KubeObject "$addons/namespaces/$ns/addoninstalls/$obj"
    Write-Step "Deleted AddonInstall $one"
  }
  foreach ($ari in $run.aris) {
    Remove-KubeObject "$addons/namespaces/$public/addonrepositoryinstalls/$ari"
    Write-Step "Deleted AddonRepositoryInstall $ari"
  }
  # VKS refuses to delete an AddonRepository while its AddonRepositoryInstall exists, which it does
  # until VKS has finished with it.
  foreach ($ari in $run.aris) {
    if (-not (Wait-Until 60 5 { $null -eq (Get-Kube "$addons/namespaces/$public/addonrepositoryinstalls/$ari") })) {
      Stop-Install "AddonRepositoryInstall $ari is still there after 5 minutes: run -Remove again later"
    }
  }
  foreach ($reg in $run.regs) {
    Remove-KubeObject "$addons/namespaces/$public/addonrepositories/$reg"
    Write-Step "Deleted AddonRepository $reg"
  }
}
# Remove-KubeObject PATH: deletes a Supervisor object, unless it is gone already
function Remove-KubeObject([string]$Path) {
  $r = Invoke-Kube DELETE $Path
  if (-not (Test-Ok $r) -and $r.Status -ne 404) { Stop-Install "could not delete $($Path.Substring($addons.Length + 1)): $(Get-ReplyError $r)" }
}

# --- Each Supervisor in turn: the one chosen, or every one for -Status ----------------------------
try {
  Connect-VCenter
  $sups = @()
  foreach ($s in (Get-Api "$nm/supervisors/summaries").items) {
    $sups += [pscustomobject]@{ id = [string]$s.supervisor; name = [string]$s.info.name; endpoint = [string]$s.info.APIEndpoint }
  }
  $names = ($sups | ForEach-Object { $_.name }) -join ', '
  $want = $Supervisor
  if (-not $want -and $sups.Count -gt 1 -and $mode -ne 'status') {
    $want = Read-Answer "vCenter has more than one Supervisor. Which one ($names)" 'pass -Supervisor NAME'
  }
  if ($want) {
    $sups = @($sups | Where-Object { $_.name -ceq $want })
    if ($sups.Count -eq 0) { Stop-Install "vCenter has no Supervisor $want (it has: $(if ($names) { $names } else { 'none' }))" }
  }
  if ($sups.Count -eq 0) { Stop-Install 'vCenter has no Supervisor' }
  foreach ($sup in $sups) {
    Connect-Supervisor $sup
    Get-State $sup
    switch ($mode) {
      'status' {
        $other = ($run.regs.Count -or $run.installs.Count)
        if ($run.service.Count -and $other) {
          Write-Host "$($sup.name): both ways, which conflict: Supervisor Service $($run.service -join ' '); per vSphere Namespace: $(Get-Summary). Keep one: -Remove asks about each."
        } elseif ($run.service.Count) {
          Write-Host "$($sup.name): every cluster (Supervisor Service $($run.service -join ' '))"
        } elseif ($other) {
          Write-Host "$($sup.name): per vSphere Namespace ($(Get-Summary))"
        } else {
          Write-Host "$($sup.name): not installed"
        }
      }
      'every-cluster' { Install-EveryCluster $sup }
      'per-namespace' { Install-PerNamespace $sup }
      'remove' { Remove-Way $sup }
    }
  }
} finally {
  # Whatever ends the run signs its vCenter session out.
  Disconnect-VCenter
}
} @args
} catch {
  # This script's own errors are one line, "install-addon: ..."; others say where they arose.
  $m = $_.Exception.Message
  if ($_.Exception -is [Management.Automation.ParameterBindingException]) { $m = "install-addon: $m -Help lists the options." }
  elseif ($m -notmatch '^install-addon: ') { $m = "install-addon: $m`n$($_.InvocationInfo.PositionMessage)" }
  $Host.UI.WriteErrorLine($m)
  # Run as a file, it exits 1; piped to iex, it leaves the session open.
  if ({}.File) { exit 1 }
}
