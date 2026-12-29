"""Run only against the isolated local Compose stack. Includes fault injection."""
import concurrent.futures
import http.client
import json
import pathlib
import subprocess
import tempfile
import time
import uuid

compose = ['docker','compose','-f','deploy/local/compose.yaml']
def dc(*args):
    return subprocess.check_output([*compose,*args],stderr=subprocess.STDOUT,text=True)

def call(path, body=None, token='', status=200, method=None, port=18080, key='', extra=()):
    c=http.client.HTTPConnection('127.0.0.1',port,timeout=8)
    raw=json.dumps(body).encode() if body is not None else b''
    c.putrequest(method or ('POST' if body is not None else 'GET'),path)
    if token:
        c.putheader('Authorization','Bearer '+token)
    if key:
        c.putheader('Idempotency-Key',key)
    for name,val in extra:
        c.putheader(name,val)
    c.putheader('Content-Type','application/json')
    c.putheader('Content-Length',str(len(raw)))
    c.endheaders(raw)
    resp=c.getresponse()
    data=resp.read()
    c.close()
    assert resp.status==status,(path,status,resp.status,data[:180])
    if not data or port==19090 or status==413:
        return {}
    obj=json.loads(data)
    if port==18080:
        assert obj['requestId']==resp.getheader('X-Request-Id')
        assert b'must-not-leak' not in data
    return obj.get('data',obj)

def stats():
    return call('/stats',port=19900)

def wait_for(check):
    for _ in range(80):
        try:
            return check()
        except (AssertionError,OSError):
            time.sleep(.2)
    return check()

def challenge(purpose='login'):
    d=call('/v1/auth/challenges',{'phone':'13800000000','purpose':purpose},'expired')
    return {'challengeId':d['challengeId'],'code':'123456'}

def tune(rps):
    config={'version':time.time_ns(),'rules':{'getMe':{'rps':rps,'timeoutMs':1500}}}
    with tempfile.TemporaryDirectory() as folder:
        p=pathlib.Path(folder)/'limits.json'
        p.write_text(json.dumps(config))
        dc('cp',str(p),'gateway:/policy/limits.json')
    time.sleep(1.4)

def run():
    wait_for(lambda:call('/readyz',port=19090))
    start=stats()
    assert call('/v1/auth/register',challenge('register'))['uid']=='42'
    session=call('/v1/auth/login',challenge(),'expired')
    t=session['accessToken']
    assert stats()['validations']==start['validations']
    print('PASS public registration, challenge and login')
    path='/v1/rooms/42/join'
    call(path,{},status=401,key='abc')
    call(path,{'uid':'999'},t,400,key='abc')
    call(path,{},t,400,key='abc',extra=[('Authorization','Bearer other')])
    call(path,{},t,405,method='GET')
    call('/v1/rooms//42/join',{},t,400,key='abc')
    call(path,{'password':'x'*66000},t,413,key='abc')
    assert stats()['rooms']==start['rooms']
    print('PASS reject invalid and ambiguous requests, no Room calls')
    before=stats()['validations']
    assert call(path,{},t,key='abc',extra=[('X-Uid','777')])=={'memberEpoch':'5','roomVersion':'7','roomId':'42'}
    s=stats()
    assert s['uid']==42 and s['validations']==before+1 and s['epoch']>0
    assert call('/v1/songs?q=test',token=t)['songs'][0]['title']=='test'
    assert call('/v1/rooms/42/media-tickets',token=t,key='ticket',method='POST')=={'ticket':'test-ticket'}
    call('/v1/rooms/77',token=t,status=403)
    print('PASS trusted identity, response projection, songs, tickets, forbidden')
    me='/v1/users/me'
    call(me,token='expired',status=401)
    old={'refreshToken':session['refreshToken']}
    nxt=call('/v1/auth/refresh',old,'expired')
    call('/v1/auth/refresh',old,status=401)
    call(path,{},nxt['accessToken'],key='def')
    assert stats()['epoch']==s['epoch']
    creds=challenge()
    def login(_):
        try:
            return call('/v1/auth/login',creds)
        except AssertionError as ex:
            if ex.args[0][2]!=401:
                raise
    with concurrent.futures.ThreadPoolExecutor(2) as pool:
        wins=[x for x in pool.map(login,range(2)) if x]
    assert len(wins)==1
    t=wins[0]['accessToken']
    assert call(me,token=nxt['accessToken'],status=401)['code']=='SESSION_REPLACED'
    call('/v1/auth/refresh',{'refreshToken':nxt['refreshToken']},status=401)
    print('PASS single-use login, refresh rotation and replacement')
    n=stats()['rooms']
    call(path,{},'slow',504,key='abc')
    assert stats()['rooms']==n
    print('PASS auth timeout fails closed')
    try:
        tune(1)
        call(me,token=t)
        call(me,token=t,status=429)
    finally:
        tune(100)
    print('PASS hot reload and rate limits')
    snapshot='/v1/rooms/42'
    try:
        call('/remove',method='POST',port=19900)
        wait_for(lambda:call(snapshot,token=t,status=503))
    finally:
        call('/restore',method='POST',port=19900)
    wait_for(lambda:call(snapshot,token=t))
    print('PASS etcd removal and address replacement')
    # Interrupt only this Compose project's etcd; the fixture lease outlives the pause.
    n=stats()['rooms']
    try:
        dc('pause','etcd')
        time.sleep(17)
        call('/readyz',port=19090,status=503)
        call(snapshot,token=t,status=503)
        assert stats()['rooms']==n
    finally:
        dc('unpause','etcd')
    wait_for(lambda:call('/readyz',port=19090))
    call(snapshot,token=t)
    print('PASS stale snapshot fails closed and recovers')
    key=uuid.uuid4().hex
    song='/v1/rooms/42/songs'
    call(song,{'songId':'99'},t,504,key=key)
    call(song,{'songId':'99'},t,key=key)
    call(song,{'songId':'98'},t,409,key=key)
    assert stats()['songs']==start['songs']+1
    print('PASS uncertain write outcome and idempotency')
    call('/v1/auth/logout',token=t,method='POST')
    call(me,token=t,status=401)
    logs=dc('logs','gateway')
    for secret in ['fixture-access-', 'fixture-refresh-', '13800000000','"code":"123456"','must-not-leak']:
        assert secret not in logs
    print('PASS logout and access-log redaction')
    # Exercise SIGTERM while an idempotent write waits for a delayed response.
    again=call('/v1/auth/login',challenge())['accessToken']
    n=stats()['songs']
    def committed():
        assert stats()['songs']==n+1
    with concurrent.futures.ThreadPoolExecutor(1) as pool:
        pending=pool.submit(call,song,{'songId':'99'},again,504,key=uuid.uuid4().hex)
        wait_for(committed)
        try:
            dc('stop','-t','12','gateway')
            pending.result()
            assert 'draining' in dc('logs','gateway')
        finally:
            dc('start','gateway')
    wait_for(lambda:call('/readyz',port=19090))
    print('PASS in-flight deadline on shutdown and restart')

if __name__=='__main__':
    run()
