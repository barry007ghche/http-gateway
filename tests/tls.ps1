# PowerShell 7. Temporary certificate, trusted only by the test client.
$ErrorActionPreference='Stop'
$key=[Security.Cryptography.RSA]::Create(2048)
$request=[Security.Cryptography.X509Certificates.CertificateRequest]::new(
    'CN=localhost',$key,[Security.Cryptography.HashAlgorithmName]::SHA256,
    [Security.Cryptography.RSASignaturePadding]::Pkcs1)
$names=[Security.Cryptography.X509Certificates.SubjectAlternativeNameBuilder]::new()
$names.AddIpAddress([ipaddress]::Loopback)
$request.CertificateExtensions.Add($names.Build())
$now=[DateTimeOffset]::UtcNow
$cert=$request.CreateSelfSigned($now.AddMinutes(-1),$now.AddMinutes(15))
$tmp=[IO.Directory]::CreateTempSubdirectory('gouqi-tls-')
$crt=Join-Path $tmp.FullName 'cert.pem'
$pem=Join-Path $tmp.FullName 'key.pem'
try {
    [IO.File]::WriteAllText($crt,$cert.ExportCertificatePem())
    [IO.File]::WriteAllText($pem,$key.ExportPkcs8PrivateKeyPem())
    $cid=docker create --network gouqi-gateway-local_default -p 127.0.0.1:18443:8080 -e ETCD_ENDPOINTS=etcd:2379 -e LISTEN=:8080 -e TLS_CERT=/cert.pem -e TLS_KEY=/key.pem gouqi-gateway-local-gateway
    if ($LASTEXITCODE -ne 0) {throw 'TLS container creation failed'}
    docker cp $crt "${cid}:/cert.pem"
    docker cp $pem "${cid}:/key.pem"
    docker start $cid | Out-Null
    Start-Sleep -Seconds 2
    python -c "import http.client,ssl,sys; c=http.client.HTTPSConnection('127.0.0.1',18443,context=ssl.create_default_context(cafile=sys.argv[1]),timeout=5);c.request('GET','/v1/users/me');r=c.getresponse();assert r.status==401 and b'AUTH_REQUIRED' in r.read()" $crt
    if ($LASTEXITCODE -ne 0) {docker logs $cid;throw 'TLS validation failed'}
    Write-Output 'PASS HTTPS certificate and protected route'
} finally {
    if ($cid) {docker rm -f $cid | Out-Null}
    $cert.Dispose()
    $key.Dispose()
    Remove-Item -LiteralPath $crt,$pem -ErrorAction SilentlyContinue
    $tmp.Delete()
}
