# ACP client that offers files and terminals, answers them with marked content, and approves everything.
import subprocess,json,sys,os,time,threading,queue
a=json.load(open(sys.argv[1]))
env={'HOME':a['home'],'PATH':os.environ['PATH'],'LANG':'C.UTF-8','AGY_CLI_DISABLE_AUTO_UPDATE':'1','AGY_CLI_FORCE_FILE_TOKEN_STORAGE':'1','CLOUD_CODE_URL':f"http://127.0.0.1:{a['port']}",'HTTPS_PROXY':'http://127.0.0.1:1','NO_PROXY':'127.0.0.1',**a.get('env',{})}
p=subprocess.Popen(a.get('wrap',[])+['agy','acp','--stdio']+a.get('args',[]),stdin=-1,stdout=-1,stderr=open(a['home']+'/stderr','w'),env=env,cwd=a['cwd'],text=True)
q=queue.Queue(); threading.Thread(target=lambda:[q.put(l) for l in p.stdout]+[q.put(None)],daemon=True).start()
def send(o): p.stdin.write(json.dumps({'jsonrpc':'2.0',**o})+'\n'); p.stdin.flush()
def call(i,m,params,t=25):
    send({'id':i,'method':m,'params':params}); end=time.time()+t
    while time.time()<end:
        try: l=q.get(timeout=1)
        except queue.Empty: continue
        if l is None: print('  EXIT',p.wait()); return None
        d=json.loads(l)
        if 'method' in d and 'id' in d:
            m2=d['method']; pr=d['params']; print('  CLIENT<-',m2,json.dumps({k:v for k,v in pr.items() if k not in('sessionId','options','toolCall')})[:200], json.dumps(pr.get('toolCall',{}))[:160] if m2=='session/request_permission' else '')
            r={}
            if m2=='session/request_permission':
                o=next((o for o in pr['options'] if o['kind'].startswith('allow')),pr['options'][0]); r={'outcome':{'outcome':'selected','optionId':o['optionId']}}
            elif m2=='fs/read_text_file': r={'content':'FROM-CLIENT\n'}
            elif m2=='terminal/create': r={'terminalId':'t1'}
            elif m2=='terminal/output': r={'output':'FROM-CLIENT-TERM\n','truncated':False,'exitStatus':{'exitCode':0}}
            elif m2=='terminal/wait_for_exit': r={'exitCode':0}
            send({'id':d['id'],'result':r}); continue
        if d.get('method')=='session/update':
            u=d['params']['update']
            if u['sessionUpdate'] in('tool_call','tool_call_update') and a.get('v',1): print('  upd',json.dumps(u)[:420])
            elif u['sessionUpdate']=='agent_message_chunk': print('  msg',json.dumps(u['content'])[:300])
            continue
        if d.get('id')==i: 
            if 'error' in d: print('  ERR',json.dumps(d['error'])[:500])
            return d.get('result')
    print('  TIMEOUT',m)
caps=a.get('caps',{'fs':{'readTextFile':True,'writeTextFile':True},'terminal':True})
r=call(1,'initialize',{'protocolVersion':1,'clientCapabilities':caps,'clientInfo':{'name':'glitched-nova','version':'1'}})
if a.get('init'): print(json.dumps(r)[:1500])
i=2
for c in a['calls']:
    print('==',json.dumps(c)[:200]); s=call(i,'session/new',{'cwd':a['cwd'],'mcpServers':a.get('mcp',[])}); i+=1
    if not s: break
    call(i,'session/prompt',{'sessionId':s['sessionId'],'prompt':[{'type':'text','text':c if isinstance(c,str) else 'CALL '+json.dumps(c)}]}); i+=1
p.kill()
