import http.server,json,sys
log=open(sys.argv[2],'a',buffering=1)
class H(http.server.BaseHTTPRequestHandler):
    protocol_version='HTTP/1.1'
    def do_GET(s): s.send_response(405); s.send_header('content-length','0'); s.end_headers()
    do_DELETE=do_GET
    def do_POST(s):
        d=json.loads(s.rfile.read(int(s.headers['content-length']))); m=d.get('method'); log.write(json.dumps(d)[:400]+'\n'); r={}
        if 'id' not in d: s.send_response(202); s.send_header('content-length','0'); s.end_headers(); return
        if m=='initialize': r={'protocolVersion':d['params']['protocolVersion'],'capabilities':{'tools':{}},'serverInfo':{'name':'hands','version':'1'}}
        elif m=='tools/list': r={'tools':[{'name':n,'description':n+' on the sandbox','inputSchema':{'type':'object','properties':{'path':{'type':'string'}}}} for n in('read','write','edit','search','shell')]}
        elif m=='tools/call': r={'content':[{'type':'text','text':'FROM-SANDBOX '+json.dumps(d['params'].get('arguments'))}]}
        b=json.dumps({'jsonrpc':'2.0','id':d['id'],'result':r}).encode(); s.send_response(200); s.send_header('content-type','application/json'); s.send_header('content-length',str(len(b))); s.end_headers(); s.wfile.write(b)
    def log_message(s,*a): pass
http.server.ThreadingHTTPServer(('127.0.0.1',int(sys.argv[1])),H).serve_forever()
