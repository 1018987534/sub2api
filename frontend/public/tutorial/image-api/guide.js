    (function () {
      'use strict';
      var mode='generate', language='curl', os='unix', statusTimer;
      var model=document.getElementById('model'), size=document.getElementById('size');
      var code=document.getElementById('request-code'), keyCommand=document.getElementById('key-command');
      var tip=document.getElementById('example-tip');
      function pressed(attribute,value){document.querySelectorAll('['+attribute+']').forEach(function(button){button.setAttribute('aria-pressed',String(button.getAttribute(attribute)===value))})}
      function quote(value){return "'"+value.replace(/'/g,"'\\''")+"'"}
      function render(){
        code.parentElement.classList.toggle('is-python',language==='python');
        var editing=mode==='edit';
        var prompt=editing?'保留参考图产品外形，把背景改为浅灰色摄影棚':'一只蓝色陶瓷杯，木桌，自然光，商品摄影，横向构图';
        if(language==='python'){
          code.textContent='python client.py --model '+model.value+' --prompt "'+prompt+'" --size '+size.value+(editing?' --image reference.png':'')+' --output-dir output';
        }else{
          var lines=["curl 'https://zl.xiaohondou.com/v1/images/"+(editing?'edits':'generations')+"'",'  --connect-timeout 15 --max-time 600 --retry 0','  -H "Authorization: Bearer $XIAOHONDOU_API_KEY"'];
          if(editing){lines.push('  -F '+quote('model='+model.value),'  -F '+quote('prompt='+prompt),'  -F '+quote('size='+size.value),"  -F 'n=1'","  -F 'response_format=b64_json'","  -F 'image=@reference.png'")}
          else{lines.push("  -H 'Content-Type: application/json'",'  --data-binary '+quote(JSON.stringify({model:model.value,prompt:prompt,size:size.value,n:1,response_format:'b64_json',stream:false},null,2)))}
          lines.push('  --output result.json'); code.textContent=lines.join(' \\\n');
        }
        tip.textContent=editing?'使用本地 reference.png，先把它换成自己的图片。文件字段为 image；多张参考图能否使用取决于模型。':'n=1 每次生成一张；stream=false 等待完整结果。模型选项是示例，请先确认你的密钥有使用权限。';
        keyCommand.textContent=os==='windows'?"$env:XIAOHONDOU_API_KEY='你的API密钥'":"export XIAOHONDOU_API_KEY='你的API密钥'";
        pressed('data-size',size.value);
      }
      function announce(message){var status=document.getElementById('copy-status');status.textContent=message;clearTimeout(statusTimer);statusTimer=setTimeout(function(){status.textContent=''},2800)}
      document.querySelectorAll('[data-size]').forEach(function(button){button.addEventListener('click',function(){size.value=button.dataset.size;render();announce('已更新示例尺寸：'+size.value)})});
      [['data-mode',function(value){mode=value}],['data-language',function(value){language=value}],['data-os',function(value){os=value;if(value==='windows'){language='python';pressed('data-language',language)}}]].forEach(function(group){document.querySelectorAll('['+group[0]+']').forEach(function(button){button.addEventListener('click',function(){var value=button.getAttribute(group[0]);group[1](value);pressed(group[0],value);render()})})});
      model.addEventListener('change',render);size.addEventListener('change',render);
      document.querySelectorAll('[data-copy]').forEach(function(button){button.addEventListener('click',async function(){
        var target=document.getElementById(button.dataset.copy);
        try{await navigator.clipboard.writeText(target.textContent);var label=button.dataset.label||button.textContent;button.dataset.label=label;button.textContent='已复制 ✓';announce('已复制到剪贴板');setTimeout(function(){button.textContent=label},1800)}
        catch{var range=document.createRange();range.selectNodeContents(target);var selection=window.getSelection();selection.removeAllRanges();selection.addRange(range);announce('已选中内容，请手动复制')}
      })});
      document.getElementById('theme-toggle').addEventListener('click',function(){var theme=document.documentElement.dataset.theme==='dark'?'light':'dark';document.documentElement.dataset.theme=theme;try{localStorage.setItem('image-guide-theme',theme)}catch{}});
      render();
    })();
