def step($op; $ref; $x; $n; $mode):
  {name:("p01_"+$op),taskReferenceName:$ref,type:"SIMPLE",
   inputParameters:{x:$x,n:$n,mode:$mode,batch:$batch}};
def chain($first; $second; $a; $b):
  [step($first;"s1";"${workflow.input.x}";$a;"normal"),
   step($second;"s2";"${s1.output.value}";$b;$mode),
   step("out";"s3";"${s2.output.value}";0;"normal")];
(if $flow=="A" then chain("add";"mul";$add;$mul)
 elif $flow=="B" then chain("mul";"add";$mul;$add)
 elif (["add","slow","zero"]|index($flow))!=null
 then [step($flow;"s1";"${workflow.input.x}";$add;$mode)]
 else error("unknown flow") end) as $tasks |
{name:"p01_math",version:1,correlationId:$batch,input:{x:$x},
 workflowDef:{name:"p01_math",version:1,schemaVersion:2,ownerEmail:"poc@example.invalid",
 tasks:$tasks,outputParameters:{value:("${"+$tasks[-1].taskReferenceName+".output.value}")}}}
+ (if $key=="" then {} else {idempotencyKey:$key,idempotencyStrategy:"RETURN_EXISTING"} end)
