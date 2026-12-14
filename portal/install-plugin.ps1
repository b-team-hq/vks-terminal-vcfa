# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0
#
# install-plugin.ps1: install the VKS Terminal portal plugin in VCF Automation and publish it to
# organizations, as a provider administrator; or remove it. It is install-plugin for Windows: the
# same questions, checks and options, in PowerShell. It adds this environment's settings to the
# plugin first (assets/config.json: the CA, and the address toolbox pods reach VCF Automation at),
# and replaces an installed VKS Terminal. It asks before it changes anything, and for whatever it is
# not given.
#
#   irm https://github.com/b-team-hq/vks-terminal-vcfa/releases/latest/download/install-plugin.ps1 | iex
#   & ([scriptblock]::Create((irm <that URL>))) -AllOrgs      # with options
#   .\install-plugin.ps1 -Help                                # a copy on disk
#
# Needs Windows PowerShell 5.1 or PowerShell 7, in FullLanguage mode. It talks to VCF Automation's
# provider API, and to GitHub only to download this release's plugin. The provider API token is read
# without echo, or from VCFA_PROVIDER_TOKEN, and is exchanged for a short-lived access token; both
# stay in memory: never a file, never a command line. Every connection to VCF Automation trusts the
# CA that toolbox pods are given (-Ca, or the root CA of its certificate once you have checked its
# fingerprint), or else this machine's CAs.
#
# Everything runs in the script block below, in its own scope: a cut-short download does not parse,
# so nothing runs, and piped to iex it leaves no variables or functions in your session.
try {
& {
[CmdletBinding(PositionalBinding = $false)]
param(
  [string]$Vcfa, [string[]]$Org, [switch]$AllOrgs, [string]$Ca, [string]$PodVcfa, [string]$Registry, [switch]$Remove,
  [switch]$Yes, [switch]$Help, [Parameter(Position = 0)][string]$Plugin
)
Set-StrictMode -Version 1
$ErrorActionPreference = 'Stop'
# The release sets this to its version (release.yml); a copy from the repository reads ../VERSION.
$ReleaseVersion = ''
$VersionFile = '../VERSION'
$Me = 'install-plugin'
$Product = 'VKS Terminal'
$Releases = 'https://github.com/b-team-hq/vks-terminal-vcfa/releases'

function Show-Usage {
  @'
usage: install-plugin.ps1 [options] [-Org ORG[,ORG...] | -AllOrgs] [-Plugin ZIP]
       install-plugin.ps1 [options] -Remove

  -Vcfa URL               VCF Automation, e.g. https://vcfa.example.com (default: asked)
  -Org ORG[,ORG...]       publish the plugin to these organizations (default: asked)
  -AllOrgs                publish it to every organization (not with -Org)
  -Ca FILE                the PEM CA that signs VCF Automation's certificate; toolbox pods trust it
                          too (default: the root CA of its certificate, once you have checked its
                          fingerprint)
  -PodVcfa URL            VCF Automation's address for toolbox pods (default: the portal's)
  -Registry REGISTRY      a private registry with a copy of this release (see docs/air-gap.md), such
                          as registry.example.com: toolbox pods pull ghcr.io/<owner>/<path> from
                          REGISTRY/<path> instead, by the same digest (default: ghcr.io)
  -Remove                 delete the plugin, for every organization (no -Org or -AllOrgs)
  -Yes                    answer yes to every question, except whether to trust a CA
  -Plugin ZIP             the plugin (default: this release's, checked against its SHA256SUMS)

The provider API token is VCFA_PROVIDER_TOKEN, or asked. A script that holds an access token for it
can set VCFA_ACCESS_TOKEN instead. Downloaded with irm, it takes options this way:
  & ([scriptblock]::Create((irm <URL>))) -AllOrgs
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
$mode = 'install'
if ($Remove) { $mode = 'remove' }
# Where to publish is one choice, made before anything is asked or sent.
if ($Org -and $AllOrgs) { Stop-Install '-Org and -AllOrgs cannot go together: pass the organizations, or -AllOrgs. Changed nothing.' }
if ($Remove -and ($Org -or $AllOrgs)) { Stop-Install '-Remove removes the plugin for every organization, and takes no -Org or -AllOrgs. Changed nothing.' }
$address = '^https://[A-Za-z0-9.-]+(:[0-9]+)?$'
$url = $Vcfa
if (-not $url) { $url = Read-Answer "VCF Automation's address (e.g. https://vcfa.example.com)" 'pass -Vcfa URL' }
$url = ($url -replace '\s', '') -replace '/$', ''
if ($url -and $url -notmatch '://') { $url = "https://$url" }   # a bare host name means https
if ($url -cnotmatch $address) { Stop-Install "VCF Automation's address must look like https://host[:port]" }
# Through -File, ORG,ORG arrives as one string
$orgs = @($Org | ForEach-Object { $_ -split ',' } | Where-Object { $_ })
$everyOrg = [bool]$AllOrgs
if ($mode -eq 'install' -and $orgs.Count -eq 0 -and -not $everyOrg) {
  $answer = Read-Answer 'Organizations to publish VKS Terminal to, separated by spaces or commas (Enter: every one)' 'pass -Org ORG or -AllOrgs'
  $orgs = @($answer -split '[,\s]+' | Where-Object { $_ })
  if ($orgs.Count -eq 0) { $everyOrg = $true }
}
foreach ($o in $orgs) {
  if ($o -notmatch '^[A-Za-z0-9._:/@+-]+$') { Stop-Install "unexpected characters in the organization name $o" }
}
$podUrl = $PodVcfa -replace '/$', ''
if ($podUrl -and $podUrl -cnotmatch $address) { Stop-Install '-PodVcfa must look like https://host[:port]' }
$registryHost = $Registry -replace '/$', ''
if ($registryHost -and $registryHost -cnotmatch '^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)*$') {
  Stop-Install '-Registry must look like registry.example.com[:port][/path], in lower case'
}
$caCerts = $null
if ($Ca) { $caCerts = Read-CaFile $Ca }

# What a run holds: the access token, and what a run stopped now leaves undone
$run = @{ bearer = [string]$env:VCFA_ACCESS_TOKEN; unfinished = ''; state = '' }

# --- The plugin: -Plugin ZIP, or this release's ---------------------------------------------------
Add-Type -AssemblyName System.IO.Compression
# Read-ZipEntry BYTES NAME: the text of the entry NAME in the zip BYTES, or nothing
function Read-ZipEntry([byte[]]$Bytes, [string]$Name) {
  try { $z = New-Object IO.Compression.ZipArchive (New-Object IO.MemoryStream (, $Bytes)) } catch { return $null }
  try {
    $e = $z.GetEntry($Name)
    if (-not $e) { return $null }
    $reader = New-Object IO.StreamReader ($e.Open())
    try { return $reader.ReadToEnd() } finally { $reader.Dispose() }
  } finally { $z.Dispose() }
}
$zip = $null
$zipName = ''
if ($Plugin) {
  if (-not (Test-Path -LiteralPath $Plugin -PathType Leaf)) { Stop-Install "cannot read $Plugin" }
  $zipName = $Plugin
  $zip = [IO.File]::ReadAllBytes((Convert-Path -LiteralPath $Plugin))
} elseif ($mode -eq 'install') {
  if (-not $version) { Stop-Install 'which plugin? Give its zip with -Plugin, or use the install-plugin.ps1 of a GitHub release' }
  $zipName = "vks-terminal-$version.zip"
  $zip = Get-ReleaseFile $zipName
}
if ($zip) {
  $text = Read-ZipEntry $zip 'manifest.json'
  if ($null -eq $text) { Stop-Install "$zipName is not a plugin zip (no manifest.json)" }
  try { $manifest = ConvertFrom-Json $text } catch { $manifest = $null }
  if (-not $manifest -or -not $manifest.name -or -not $manifest.vendor -or -not $manifest.version) { Stop-Install "$zipName has no plugin manifest" }
} else {
  $manifest = [pscustomobject]@{ name = 'VKS Terminal'; vendor = 'vks-terminal' }
}
$pluginName = [string]$manifest.name
$vendor = [string]$manifest.vendor

# --- Trust: -Ca, or the root CA of VCF Automation's certificate ------------------------------------
# Every call trusts this CA only, and toolbox pods trust it too. Without -Ca, it is the root CA of
# VCF Automation's certificate, once you have checked its fingerprint. Windows completes the chain
# from the certificates VCF Automation sends and from its own stores, so that root may be one this
# machine trusts already (a corporate or public CA): it is shown and asked about all the same, since
# pods do not have this machine's CAs. With no root CA in the chain, a certificate this machine
# trusts is taken for one from a public CA, which pods trust too.
$hostName = (($url -replace '^https://', '') -split ':')[0]
if (-not $caCerts) {
  $seen = Get-Certificates "$url/"
  $candidates = New-Object Security.Cryptography.X509Certificates.X509Certificate2Collection
  $candidates.AddRange($seen.Sent)
  [void]$candidates.Add($seen.Leaf)   # a self-signed certificate is its own root
  $root = [VksInstall1.Http]::Signer($candidates, $seen.Leaf, $seen.Sent)
  if ($root) {
    Confirm-Trust $root 'VCF Automation' $hostName 'Trust this CA, here and in toolbox pods?'
    $caCerts = @($root)
  } elseif ((Invoke-Https GET "$url/" (New-Trust system) -Timeout 30).Status -ne 0) {
    Write-Note "This machine trusts VCF Automation's certificate, and its chain has no root CA: taken for a public CA, which toolbox pods trust too (if it is not, pass it with -Ca FILE)"
  } else {
    Stop-Install "this machine does not trust VCF Automation's certificate, and its chain has no root CA: pass the CA with -Ca FILE"
  }
}
if ($caCerts) { $vcfaTrust = New-Trust roots $caCerts } else { $vcfaTrust = New-Trust system }
$r = Invoke-Https GET "$url/" $vcfaTrust -Timeout 30
if ($r.Status -eq 0) { Stop-Install "VCF Automation's certificate does not verify$(if ($Ca) { " with the CA in $Ca" }) ($($r.Error))" }

# --- VCF Automation's API -------------------------------------------------------------------------
function ConvertTo-JsonText($Value) { return (ConvertTo-Json -InputObject $Value -Depth 20 -Compress) }
# Invoke-Api METHOD PATH [BODY]: a call to the provider API; its reply, or the run ends
function Invoke-Api([string]$Method, [string]$Path, $Body = $null) {
  $r = Invoke-Https $Method "$url$Path" $vcfaTrust @{ Authorization = "Bearer $($run.bearer)"; Accept = 'application/json;version=9.1.0' } $Body
  if (-not (Test-Ok $r)) { Stop-Install "$Method ${Path}: $(Get-ReplyError $r)" }
  return $r
}

# --- Log in: the provider API token, exchanged for an access token --------------------------------
if (-not $run.bearer) {
  $token = [string]$env:VCFA_PROVIDER_TOKEN
  if (-not $token) { $token = Read-Answer 'VCF Automation provider API token (hidden)' 'set VCFA_PROVIDER_TOKEN' -Secret }
  if (-not $token) { Stop-Install 'no API token' }
  $form = 'grant_type=refresh_token&refresh_token=' + [Uri]::EscapeDataString($token)
  $token = ''
  $r = Invoke-Https POST "$url/oauth/provider/token" $vcfaTrust @{ Accept = 'application/json' } $form 'application/x-www-form-urlencoded'
  $form = ''
  if ($r.Status -ne 200) { Stop-Install "VCF Automation did not accept the provider API token ($(Get-ReplyError $r))" }
  try { $run.bearer = [string](ConvertFrom-Json $r.Text).access_token } catch { $run.bearer = '' }
  # Ended when this script ends. An access token from VCFA_ACCESS_TOKEN is the caller's: left as it is.
  $run.ownSession = Test-TokenOk $run.bearer
}
if (-not (Test-TokenOk $run.bearer)) { Stop-Install 'no access token, or an unexpected one' }

# Everything after the login ends the session it made, however it ends.
try {
  # --- What changes, asked before anything does -----------------------------------------------------
  $list = ConvertFrom-Json (Invoke-Api GET /cloudapi/extensions/ui).Text
  $installed = @()
  foreach ($p in $list) { if ([string]$p.pluginName -ceq $pluginName -and [string]$p.vendor -ceq $vendor) { $installed += $p } }
  $ids = @($installed | ForEach-Object { [string]$_.id })
  $old = ($installed | ForEach-Object { [string]$_.version }) -join ', '
  foreach ($i in $ids) { if ($i -notmatch '^[A-Za-z0-9:._-]+$') { Stop-Install "unexpected plugin ID $i" } }
  if ($mode -eq 'remove') {
    if ($ids.Count -eq 0) { Write-Step "$pluginName is not installed"; return }
    if (-not (Confirm-Change "Remove $pluginName $old from VCF Automation, for every organization?")) { Stop-Install 'Changed nothing.' }
  } else {
    $refs = @()
    foreach ($o in $orgs) {
      $values = @((ConvertFrom-Json (Invoke-Api GET "/cloudapi/1.0.0/orgs?filter=$([Uri]::EscapeDataString("name==$o"))").Text).values)
      $oid = ''
      if ($values.Count -gt 0 -and $values[0]) { $oid = [string]$values[0].id }
      if (-not $oid) { Stop-Install "VCF Automation has no organization $o. Changed nothing." }
      $refs += [ordered]@{ name = $o; id = $oid }
    }
    $new = [string]$manifest.version
    if ($everyOrg) { $who = 'every organization' } else { $who = "$($orgs -join ' ') only" }
    # This environment's settings go into the plugin before anything changes.
    $config = [ordered]@{}
    if ($podUrl) { $config.vcfaUrl = $podUrl }
    if ($caCerts) { $config.ca = ($caCerts | ForEach-Object { ConvertTo-Pem $_ }) -join '' }
    if ($registryHost) { $config.registry = $registryHost }
    $buffer = New-Object IO.MemoryStream
    $buffer.Write($zip, 0, $zip.Length)
    $buffer.Position = 0
    $z = New-Object IO.Compression.ZipArchive ($buffer, [IO.Compression.ZipArchiveMode]::Update, $true)
    try {
      $e = $z.GetEntry('assets/config.json')
      if ($e) { $e.Delete() }
      $w = New-Object IO.StreamWriter (($z.CreateEntry('assets/config.json')).Open(), (New-Object Text.UTF8Encoding $false))
      try { $w.Write((ConvertTo-JsonText $config)) } finally { $w.Dispose() }
    } finally { $z.Dispose() }
    $prepared = $buffer.ToArray()
    if ($null -eq (Read-ZipEntry $prepared 'manifest.json')) { Stop-Install 'could not add the settings to the plugin zip' }
    $scope = @($manifest.scope)
    $registration = ConvertTo-JsonText ([ordered]@{
        pluginName = $pluginName; vendor = $vendor; description = $manifest.description; version = $new
        license = $manifest.license; link = $(if ($manifest.link) { [string]$manifest.link } else { '' })
        tenant_scoped = ($scope -ccontains 'tenant'); provider_scoped = ($scope -ccontains 'service-provider'); enabled = $true
      })
    if ($ids.Count -gt 0) { $q = "Replace $pluginName $old in VCF Automation with $new, published to ${who}?" }
    else { $q = "Install $pluginName $new in VCF Automation, published to ${who}?" }
    if (-not (Confirm-Change $q)) { Stop-Install 'Changed nothing.' }
  }

  # --- Remove the installed plugin ----------------------------------------------------------------
  foreach ($i in $ids) {
    Write-Step "Removing $pluginName $old ($i)"
    [void](Invoke-Api DELETE "/cloudapi/extensions/ui/$i")
  }
  if ($mode -eq 'remove') { Write-Host "Removed $pluginName."; return }

  # --- Register, upload and publish the prepared plugin --------------------------------------------
  $run.unfinished = "$pluginName is not installed now"
  Write-Step "Registering $pluginName $new"
  $id = ''
  $r = Invoke-Api POST /cloudapi/extensions/ui $registration
  try { $id = [string](ConvertFrom-Json $r.Text).id } catch { $id = '' }
  if ($id -notmatch '^[A-Za-z0-9:._-]+$') { Stop-Install 'VCF Automation returned no plugin ID' }
  $r = Invoke-Api POST "/cloudapi/extensions/ui/$id/plugin" (ConvertTo-JsonText ([ordered]@{ fileName = 'plugin.zip'; size = $prepared.Length }))
  $upload = ''
  if ([string]$r.Header('Link') -match '<([^>]+)>[^<]*rel="upload:default"') { $upload = $Matches[1] }
  if (-not $upload.StartsWith("$url/", [StringComparison]::Ordinal)) {
    Stop-Install "VCF Automation gave no upload address for the plugin, or one elsewhere: $(if ($upload) { $upload } else { 'none' })"
  }
  Write-Step "Uploading the plugin ($($prepared.Length) bytes)"
  $r = Invoke-Https PUT $upload $vcfaTrust @{ Authorization = "Bearer $($run.bearer)" } $prepared 'application/octet-stream' -Timeout 300
  if (-not (Test-Ok $r)) { Stop-Install "PUT ${upload}: $(Get-ReplyError $r)" }
  # VCF Automation unpacks the upload; its status is "unavailable" until then.
  if (-not (Wait-Until 60 2 { $run.state = [string](ConvertFrom-Json (Invoke-Api GET "/cloudapi/extensions/ui/$id").Text).plugin_status; $run.state -eq 'ready' })) {
    Stop-Install "VCF Automation did not accept the plugin (its status after 2 minutes: $(if ($run.state) { $run.state } else { 'unknown' }))"
  }
  $run.unfinished = "$pluginName is installed, and not published"
  if ($everyOrg) { [void](Invoke-Api POST "/cloudapi/extensions/ui/$id/tenants/publishAll") }
  else { [void](Invoke-Api POST "/cloudapi/extensions/ui/$id/tenants/publish" (ConvertTo-JsonText @($refs))) }
  $run.unfinished = ''
  Write-Host "Installed $pluginName $new ($id), published to $who. Users find it in the portal's navigation; a portal that was open needs a reload."
} catch {
  # A run stopped here says what it leaves undone.
  if (-not $run.unfinished) { throw }
  $m = $_.Exception.Message
  if ($m -notmatch "^${Me}: ") { $m = "${Me}: $m" }
  throw "$m`n${Me}: $($run.unfinished): run this again"
} finally {
  # End the session the provider API token was exchanged for.
  if ($run.ownSession) {
    # Best effort, as install-addon.ps1 ends its vCenter session: a failed call is a reply, not an error.
    [void](Invoke-Https DELETE "$url/cloudapi/1.0.0/sessions/current" $vcfaTrust @{ Authorization = "Bearer $($run.bearer)"; Accept = 'application/json;version=9.1.0' } -Timeout 30)
    $run.bearer = ''
  }
}
} @args
} catch {
  # This script's own errors are one line, "install-plugin: ..."; others say where they arose.
  $m = $_.Exception.Message
  if ($_.Exception -is [Management.Automation.ParameterBindingException]) { $m = "install-plugin: $m -Help lists the options." }
  elseif ($m -notmatch '^install-plugin: ') { $m = "install-plugin: $m`n$($_.InvocationInfo.PositionMessage)" }
  $Host.UI.WriteErrorLine($m)
  # Run as a file, it exits 1; piped to iex, it leaves the session open.
  if ({}.File) { exit 1 }
}
