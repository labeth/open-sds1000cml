# ENGMODEL-OWNER-UNIT: FU-FPGA-BUILD
# comp_square.tcl -- adds the probe-compensation square to a fitted image:
# ball A11 at 1 kHz, 50 %. build.ts runs it after the fit:
#   quartus_cdb -t comp_square.tcl <project> <clocks in half a period> <attempt>
#
# On the newer boards (the DL+, the SDS1152CML+) A11 feeds the front's
# probe-comp terminal, as the factory image drives it; on the SDS1102CML+ the
# terminal has a source of its own. The images are nearly full and meet 250 MHz
# on few placements; an edit of the fitted netlist leaves theirs as it is,
# where the same counter in top.v would draw a new one.
#
# A 17-bit shift register with xnor feedback (taps 17, 14) counts from
# zero, its power-up state, on the core PLL's third clock (125 MHz on the CML+,
# half the encode clock on the DL+). The last state of a half period returns it
# to zero and toggles A11.
# TRLC-LINKS: REQ-SDS-295
load_package chip_planner

proc must {what ok} { if {!$ok} { error "comp_square: $what failed" } }

# The state after n steps from zero.
proc state {n} {
 set s 0
 for {set i 0} {$i<$n} {incr i} {
  set b [expr {(($s>>16)^($s>>13)^1)&1}]
  set s [expr {(($s<<1)|$b)&0x1ffff}]
 }
 return $s
}

# output_of: the port of that type, made if missing; type * is the first there is.
proc output_of {node type} {
 foreach_in_collection p [get_oports -node $node] {
  if {$type eq "*" || [get_port_info -node $node -port_id $p -type oport -info "Port Type"] eq $type} { return $p }
 }
 return [make_output_port -node $node -port_type $type]
}
proc wire {src type dst port} {
 set has 0
 foreach_in_collection p [get_iports -node $dst] {
  if {[get_port_info -node $dst -port_id $p -type iport -info "Port Type"] eq $port} { set has 1 }
 }
 if {!$has} { make_input_port -node $dst -port_type $port }
 must "$port of node $dst" [make_ape_connection -src_node $src -src_port [output_of $src $type] -dst_node $dst -port_type $port]
}
proc cell {kind name loc} {
 add_new_cell -cell_name $name -$kind -location $loc
 set n [get_node_by_name -name $name]
 must "cell $name" [expr {$n>=0}]
 return $n
}
# lut: inputs is a list of {node output-type}, on DATAA, DATAB, DATAC, DATAD.
proc lut {name loc mask inputs} {
 set n [cell comb $name $loc]
 must "mask of $name" [set_node_info -node $n -info "Sum LUT Mask" $mask]
 foreach in $inputs port {DATAA DATAB DATAC DATAD} {
  if {$in ne ""} { wire [lindex $in 0] [lindex $in 1] $n $port }
 }
 return $n
}

set STEPS [lindex $quartus(args) 1]
must "a count of 4 to 65535" [expr {$STEPS>=4 && $STEPS<=65535}]
project_open [lindex $quartus(args) 0]
read_netlist

# The clock's global buffer, what each logic block holds, and its registers.
set clock -1
foreach_in_collection n [get_nodes -type all] {
 set loc [get_node_info -node $n -info "Location Index"]
 if {[regexp {^(LCCOMB|FF)_(X(\d+)_Y\d+)_N(\d+)$} $loc -> kind lab x cell]} {
  set used($lab,[expr {$cell/2}]) 1
  if {$kind eq "FF"} { lappend registers($lab) $n } else { set column($x) 1 }
 } elseif {[regexp {^CLKCTRL} $loc] && [regexp {pll:pll\|.*clk\[2\]~clkctrl$} [get_node_info -node $n -info Name]]} { set clock $n }
}
must "finding the clock" [expr {$clock>=0}]
set pin [get_node_by_name -name a11~output]
must "finding A11" [expr {$pin>=0}]

# joinable: a block's registers share its clock and control lines, so the new
# ones go only where every register runs on their clock with no control in use.
proc joinable {lab} {
 global registers clock
 if {![info exists registers($lab)]} { return 1 }
 foreach n $registers($lab) {
  foreach_in_collection p [get_iports -node $n] {
   set type [get_port_info -node $n -port_id $p -type iport -info "Port Type"]
   set from [get_port_info -node $n -port_id $p -type iport -info "Input Port Source Atom Id"]
   if {$type eq "CLK" ? $from ne $clock : $type ne "DATAIN" && ![string match -nocase "vcc" $from] && ![string match -nocase "gnd" $from]} { return 0 }
  }
 }
 return 1
}
# The free cells (a logic cell with its register) of those blocks, outward from
# the block with the most: the empty blocks first, which take any cell, then the
# part-used ones, of which every further attempt passes over the nearest four
# (some have no inputs left). Memory, multiplier and pin columns hold no logic cells.
set blocks {}
foreach x [lsort -integer [array names column]] {
 for {set y 1} {$y<=23} {incr y} {
  set free {}
  for {set k 0} {$k<16} {incr k} { if {![info exists used(X${x}_Y$y,$k)]} { lappend free X${x}_Y${y}_$k } }
  if {[llength $free] && [joinable X${x}_Y$y]} { lappend blocks [list [llength $free] $x $y $free] }
 }
}
set places {}
set blocks [lsort -integer -decreasing -index 0 $blocks]
foreach {- cx cy} [lindex $blocks 0] break
set empty {}
set partial {}
foreach b $blocks {
 foreach {n x y free} $b break
 lappend [expr {$n==16 ? "empty" : "partial"}] [list [expr {abs($x-$cx)+abs($y-$cy)}] $free]
}
set partial [lrange [lsort -integer -index 0 $partial] [expr {4*[lindex $quartus(args) 2]}] end]
foreach b [concat [lsort -integer -index 0 $empty] $partial] { set places [concat $places [lindex $b 1]] }
# next_cell: the next free place as {logic-cell location, register location}.
proc next_cell {} {
 global places
 must "finding a free cell" [llength $places]
 regexp {^(.*)_(\d+)$} [lindex $places 0] -> lab k
 set places [lrange $places 1 end]
 return [list LCCOMB_${lab}_N[expr {2*$k}] FF_${lab}_N[expr {2*$k+1}]]
}
# register: a register in the next free place; at holds the logic cell's.
proc register {name} {
 global at
 while 1 {
  foreach {lc ff} [next_cell] break
  # the device has no block in some places of its logic columns
  if {![catch {cell ff $name $ff} n]} { set at($name) $lc; return $n }
 }
}
puts "comp_square: [llength $places] places in [llength $blocks] blocks"

# hit follows the end state by two clocks, through a register per four bits and
# its own, so the state it looks for comes two before the last. Its low 16 bits
# tell it from every state before it.
set end [state [expr {$STEPS-3}]]
for {set i 0; set v 0} {$i<$STEPS-3} {incr i} {
 must "a count whose end shows in 16 bits" [expr {($v&0xffff)!=($end&0xffff)}]
 set v [expr {(($v<<1)|((($v>>16)^($v>>13)^1)&1))&0x1ffff}]
}
for {set i 0} {$i<17} {incr i} { set s($i) [register comp_square_s$i] }
foreach n {h0 h1 h2 h3 hit q} { set $n [register comp_square_$n] }
for {set g 0} {$g<4} {incr g} {
 set in {}
 for {set i 0} {$i<4} {incr i} { lappend in [list $s([expr {4*$g+$i}]) REGOUT] }
 wire [lut comp_square_dh$g $at(comp_square_h$g) [format %04X [expr {1<<(($end>>(4*$g))&15)}]] $in] COMBOUT [set h$g] DATAIN
}
wire [lut comp_square_dhit $at(comp_square_hit) 8000 [list [list $h0 REGOUT] [list $h1 REGOUT] [list $h2 REGOUT] [list $h3 REGOUT]]] COMBOUT $hit DATAIN
# Each stage takes the one before it, the first the feedback, zero after the
# last state: A and not B; not (A xor B) and not C. A11's register toggles on
# it: A xor B.
for {set i 0} {$i<17} {incr i} {
 if {$i} { set in [list [list $s([expr {$i-1}]) REGOUT] [list $hit REGOUT]]; set mask 2222
 } else { set in [list [list $s(16) REGOUT] [list $s(13) REGOUT] [list $hit REGOUT]]; set mask 0909 }
 wire [lut comp_square_d$i $at(comp_square_s$i) $mask $in] COMBOUT $s($i) DATAIN
 wire $clock * $s($i) CLK
}
wire [lut comp_square_dq $at(comp_square_q) 6666 [list [list $q REGOUT] [list $hit REGOUT]]] COMBOUT $q DATAIN
foreach n [list $h0 $h1 $h2 $h3 $hit $q] { wire $clock * $n CLK }
wire $q REGOUT $pin IN
must "checking and routing the edit" [check_netlist_and_save]
project_close
