// Run before ttyd's bundled client. No password, no URL bearer token.
// The separate terminal origin holds only an exchanged, session-bound proof.
(()=>{
 const proof=sessionStorage.getItem('valkyrie.terminal.proof.v2')||'';
 if(!/^[A-Za-z0-9_-]{43}$/.test(proof))return;
 const prefix='/__valkyrie/';
 const isLocal=(value,path)=>{
   const u=new URL(value,location.href);
   return (u.protocol==='https:'||u.protocol==='wss:')&&u.host===location.host&&u.pathname===path;
 };
 const NativeWS=window.WebSocket;
 window.WebSocket=class extends NativeWS{
   constructor(url,protocols){
     if(isLocal(url,'/ws')){
       const target=new URL(url,location.href);target.pathname=prefix+'ws';
       super(target.href,['tty','valkyrie.'+proof]);
     }else{super(url,protocols);}
   }
 };
 const nativeFetch=window.fetch.bind(window);
 window.fetch=(input,init)=>{
   const raw=input instanceof Request?input.url:input;
   if(isLocal(raw,'/token')){
     const options={...init,headers:new Headers(init?.headers||(input instanceof Request?input.headers:undefined))};
     options.headers.set('X-Valkyrie-Proof',proof);
     return nativeFetch(prefix+'token',options);
   }
   return nativeFetch(input,init);
 };
 // Some ttyd versions obtain the /token response using XMLHttpRequest instead.
 const open=XMLHttpRequest.prototype.open,send=XMLHttpRequest.prototype.send;
 XMLHttpRequest.prototype.open=function(method,url,...args){
   this.__valkyrieToken=isLocal(url,'/token');
   return open.call(this,method,this.__valkyrieToken?prefix+'token':url,...args);
 };
 XMLHttpRequest.prototype.send=function(...args){
   if(this.__valkyrieToken)this.setRequestHeader('X-Valkyrie-Proof',proof);
   return send.apply(this,args);
 };
})();
