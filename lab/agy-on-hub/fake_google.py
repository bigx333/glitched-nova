# Fake Google server. A prompt "CALL <json>" makes the model call that tool once, then answer.
import http.server,json,sys,re
port=int(sys.argv[1]); d=sys.argv[2]; n=[0]
M={'gemini-lab-a':{'displayName':'Gemini Lab A','supportsImages':True,'supportsThinking':True,'recommended':True,'maxTokens':1000000,'maxOutputTokens':65536,'model':'MODEL_PLACEHOLDER_M1','apiProvider':'API_PROVIDER_GOOGLE_GEMINI','modelProvider':'MODEL_PROVIDER_GOOGLE','quotaInfo':{'remainingFraction':0.6,'resetTime':'2027-01-01T00:00:00Z'}}}
class H(http.server.BaseHTTPRequestHandler):
    protocol_version='HTTP/1.1'
    def do_CONNECT(s): s.send_response(502); s.send_header('content-length','0'); s.end_headers(); s.close_connection=True
    def do_GET(s): s.any()
    def do_POST(s): s.any()
    def any(s):
        if 'chunked' in s.headers.get('transfer-encoding',''):
            b=b''
            while True:
                k=int(s.rfile.readline().split(b';')[0],16); b+=s.rfile.read(k); s.rfile.readline()
                if k==0: break
        else: b=s.rfile.read(int(s.headers.get('content-length',0)))
        ct='application/json'; out={}
        if 'loadCodeAssist' in s.path: out={'currentTier':{'id':'standard-tier','name':'Lab'},'allowedTiers':[{'id':'standard-tier','isDefault':True}],'cloudaicompanionProject':'lab-project'}
        elif 'fetchAvailableModels' in s.path: out={'models':M,'defaultAgentModelId':'gemini-lab-a','agentModelSorts':[{'displayName':'Recommended','groups':[{'modelIds':['gemini-lab-a']}]}]}
        elif 'eneratContent' in s.path or 'enerateContent' in s.path:
            n[0]+=1; open(f'{d}/req{n[0]}.json','wb').write(b)
            r=json.loads(b); r=r.get('request',r); cs=r.get('contents',[])
            call=None
            for i,c in enumerate(cs):
                for p in c.get('parts',[]):
                    m=re.search(r'CALL (\{.*\})',p.get('text',''),re.S)
                    if m and c.get('role')=='user':
                        try: call=(i,json.JSONDecoder().raw_decode(m.group(1))[0])
                        except Exception: pass
            done=call and any('functionResponse' in p for c in cs[call[0]+1:] for p in c.get('parts',[]))
            parts=[{'functionCall':call[1]}] if call and not done else [{'text':'LAB-REPLY'}]
            ct='text/event-stream' if 'stream' in s.path else ct
            o={'response':{'candidates':[{'content':{'role':'model','parts':parts},'finishReason':'STOP'}],'usageMetadata':{'promptTokenCount':5,'candidatesTokenCount':2,'totalTokenCount':7}}}
            out=o
        body=json.dumps(out).encode()
        if ct!='application/json': body=b'data: '+body+b'\r\n\r\n'
        s.send_response(200); s.send_header('content-type',ct); s.send_header('content-length',str(len(body))); s.end_headers(); s.wfile.write(body)
    def log_message(s,*a): pass
http.server.ThreadingHTTPServer(('127.0.0.1',port),H).serve_forever()
