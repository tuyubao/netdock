import {useLayoutEffect,useRef} from 'react'
import DOMPurify from 'dompurify'
import {Bold,Italic,List,ListOrdered,Heading3,Undo2,Redo2,Unlink,Link,RemoveFormatting} from 'lucide-react'
import {say} from './i18n'
import type {Locale,PortalOverview} from './types'

const clean=(html:string)=>DOMPurify.sanitize(html,{
  ALLOWED_TAGS:['div','br','p','strong','b','i','em','ol','ul','li','a','h3','h2','blockquote','pre','code','u'],
  ALLOWED_ATTR:['href'],ALLOW_DATA_ATTR:false,ALLOW_ARIA_ATTR:false,ALLOWED_URI_REGEXP:/^https:\/\//i
})
export function excerpt(html:string){
  const el=document.createElement('div')
  el.innerHTML=clean(html)
  return el.textContent?.trim() || ''
}

export function Content({body,rich}:{body:string;rich?:boolean}){
  return rich?<div className="formatted" dangerouslySetInnerHTML={{__html:clean(body)}}/>:<p>{body}</p>
}

export function Editor({locale,body,rich,guide=false,onChange}:{guide?:boolean;locale:Locale;body:string;rich?:boolean;onChange:(value:string,rich:boolean)=>void}){
  const ref=useRef<HTMLDivElement>(null)
  useLayoutEffect(()=>{
    const el=ref.current!
    if(rich)el.innerHTML=clean(body)
    else el.textContent=body
  },[])
  const tools=[
    ...(guide?[[Undo2,'undo','撤销','Undo'],[Redo2,'redo','重做','Redo']] as const:[]),
    [Bold,'bold','加粗','Bold'],[Italic,'italic','斜体','Italic'],[Heading3,'formatBlock','小标题','Heading'],
    [ListOrdered,'insertOrderedList','步骤','Numbered list'],[List,'insertUnorderedList','列表','List'],
    [Link,'createLink','插入链接','Link'],
    ...(guide?[[Unlink,'unlink','移除链接','Unlink']] as const:[]),
    [RemoveFormatting,'removeFormat','清除格式','Clear formatting']
  ] as const
  function sync(){
    const el=ref.current!
    if(!el.childElementCount)onChange(el.textContent||'',false)
    else onChange(clean(el.innerHTML),true)
  }
  function command(name:string,block="h3"){
    ref.current!.focus()
    let value=name==='formatBlock'?block:''
    if(name==='createLink'){
      value=window.prompt(say(locale,'输入 HTTPS 链接','Enter HTTPS link'),'https://')?.trim()||''
      if(!value)return
      if(!/^https:\/\/[^/\s]+/i.test(value))return window.alert(say(locale,'请输入完整的 HTTPS 地址','Enter a full HTTPS URL'))
    }
    document.execCommand(name,false,value)
    sync()
  }
  return <div className="rich-field">
    <div className="rich-tools" role="group" aria-label={say(locale,'富文本编辑','Rich text editing')}>
      {guide&&<select aria-label={say(locale,'段落格式','Block format')} value="" onChange={e=>command('formatBlock',e.target.value)}>
        <option disabled value="">{say(locale,'段落格式','Block format')}</option>
        <option value="p">{say(locale,'正文','Paragraph')}</option>
        <option value="h2">{say(locale,'章节标题','Section title')}</option>
        <option value="h3">{say(locale,'小标题','Subheading')}</option>
        <option value="blockquote">{say(locale,'提示引用','Quote')}</option>
        <option value="pre">{say(locale,'代码块','Code block')}</option>
      </select>}
      {tools.filter(([,name])=>!guide||name!=='formatBlock').map(([Icon,name,zh,en])=><button key={name} type="button" title={say(locale,zh,en)} aria-label={say(locale,zh,en)}
      onMouseDown={e=>e.preventDefault()} onClick={()=>command(name)}><Icon size={17}/></button>)}</div>
    <div className="formatted" role="textbox" aria-multiline="true" aria-label={say(locale,'内容','Content')} contentEditable ref={ref} onInput={sync}
      onDrop={e=>e.preventDefault()} onPaste={e=>{
        e.preventDefault()
        const html=guide?clean(e.clipboardData.getData('text/html')):''
        if(html&&excerpt(html))document.execCommand('insertHTML',false,html)
        else document.execCommand('insertText',false,e.clipboardData.getData('text/plain'))
        sync()
      }}/>
  </div>
}

export type AppClient=PortalOverview['clients'][number]
export function template(c:AppClient,locale:Locale){
  const tr=(zh:string,en:string)=>say(locale,zh,en)
  const v2n=c.subscription_format==='v2ray'&&/v2rayn(?!g)/i.test(c.name)
  const steps={
    clash:[
      /verge/i.test(c.name)?tr('打开「订阅」，在顶部粘贴链接，点击「导入」。等待新的订阅卡片出现。','Open Profiles, paste the URL and click Import. Wait for the new profile card.'):tr('在配置页添加远程订阅，粘贴链接并保存。','Add a remote profile, paste the URL and save.'),
      tr('选中新配置，在「代理」中打开策略组，选择自动选择或一个可用节点。','Select the new profile and choose an available server in a proxy group.'),
      tr('在首页或设置中开启「系统代理」。如系统请求授权，请确认应用名称后再允许。','Enable System Proxy in Home or Settings. Verify the app name before granting permission.')
    ],
    surge:[
      tr('打开配置列表，选择从 URL 下载配置。粘贴复制的地址并确认下载。','Open Profiles, choose Download from URL, paste the copied address and confirm.'),
      tr('切换到新下载的配置，在策略组中选择可用节点。原配置可以保留，方便以后切换。','Switch to the new profile and choose a server in a policy group. Keep the previous profile for later use.'),
      tr('启动 Surge。Mac 上开启系统代理，iPhone 或 iPad 上按系统提示允许添加 VPN 配置。','Start Surge. Enable System Proxy on Mac or approve the VPN profile on iOS or iPadOS.')
    ],
    v2ray:v2n?[
      tr('打开 v2rayN，进入「订阅分组」→「订阅分组设置」，点击「添加」。','Open Subscription group settings in v2rayN and click Add.'),
      tr('备注填写 NetDock，将复制的完整链接粘贴到「可选地址」或「地址」，保存。','Enter NetDock as the remark, paste the full URL in the address field and save.'),
      tr('在「订阅分组」菜单中更新全部订阅。首次使用且还没有可用节点时，选择「不通过代理」更新。','Update all subscriptions. For the initial fetch without an active server, select Update without proxy.'),
      tr('在 NetDock 分组中选中节点，按 Enter 设为活动服务器。在系统托盘右键点击 v2rayN，选择「系统代理」→「自动配置系统代理」。','Select a server in NetDock and press Enter to activate it. In the tray menu choose System proxy → Set system proxy.')
    ]:[
      tr('打开订阅分组设置，添加名为 NetDock 的分组，将链接粘贴到订阅地址并保存。','Add a group named NetDock in subscription settings, paste the URL and save.'),
      tr('返回列表，更新订阅，等待节点出现。','Return to the list and update subscriptions to load the servers.'),
      tr('选择一个节点并启动连接。首次连接时按设备提示确认权限。','Select a server and connect. Review the device permission prompt.')
    ],
    singbox:[
      tr('新建配置，选择远程类型，填写名称和链接并保存。','Add a remote profile with a name and URL and save.'),
      tr('等待下载完成，选中此配置作为当前配置。','Wait for the download and select the new profile.'),
      tr('打开连接开关，确认系统的网络权限提示。','Switch on the connection and review the network permission prompt.')
    ],
    links:[
      tr('此地址返回节点链接列表。请在自己的设备上打开复制的地址。','Open the copied URL on your device to see individual node links.'),
      tr('完整复制需要的节点所在的一行，在客户端选择从剪贴板导入。','Copy the entire line for one node and import it from the clipboard in your app.'),
      tr('选择导入的节点并启动连接。','Select the imported node and connect.')
    ]
  }[c.subscription_format]
  const install=v2n?tr('在官方发布页展开 Assets。普通 Windows 电脑选 x64，ARM 设备选 arm64。下载对应的压缩包，完整解压到可写目录，再运行 v2rayN.exe。','Open Assets on the official release page. Pick x64 or arm64 for your Windows device. Extract the full archive into a writable folder and run v2rayN.exe.'):
    tr('点击「下载客户端」，选择与设备系统匹配的版本并安装。','Click Download app and install the version for your device.')
  const update=c.subscription_format==='links'?tr('手动导入的节点不会自动更新。节点变更后重新打开列表并导入新链接。','Manually imported nodes do not refresh. Reopen the list and reimport changed links.'):
    c.subscription_format==='surge'?tr('配置有变化时，更新托管配置。若没有更新入口，请重新从 URL 下载并选中新配置。','Refresh the managed profile. If no update option is available, download from URL again and select the new profile.'):
    tr('节点有变化时，在客户端更新原订阅即可。如果你已重新生成订阅，请先替换旧地址，再更新。','Refresh the existing subscription when servers change. If you regenerated the link, replace the old URL first.')
  return '<h3>'+tr('安装与准备','Before you start')+'</h3><p>'+install+'</p><p>'+
    tr('回到此窗口，点击「复制订阅」。若显示「生成订阅」，请先生成再复制。','Return here and click Copy link. If Generate appears, generate your subscription first.')+
    '</p><h3>'+tr('导入与连接','Import and connect')+'</h3><ol><li>'+steps.join('</li><li>')+
    '</li></ol><h3>'+tr('检查连接与更新','Check and update')+'</h3><p>'+
    tr('打开浏览器访问常用网站，查看客户端是否有流量记录。若无法连接，先确认账号有效且有剩余流量，再尝试切换节点。','Open a website and check the app for traffic. If it fails, check account validity and quota, then try another server.')+
    '</p><p>'+update+'</p><blockquote>'+
    tr('导入后列表为空？请重新复制此客户端对应的完整链接，确认没有多余空格。仍为空时，请联系管理员确认已分配节点。','Empty list? Copy the full link for this app again without spaces. If still empty, ask your administrator to check server assignments.')+'</blockquote>'
}
