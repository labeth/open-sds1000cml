// ENGMODEL-OWNER-UNIT: FU-RTL-ACQ-SRAM-TOP
`timescale 1ns/1ps
// ADR-STREAM-IMAGE: the external SRAM as the stream's FIFO ("drum").
//
// The SRAM has no address bus: an external counter, stepped by each K2 pulse,
// is the only pointer, shared by reads and writes and moving forward only
// (spec 12 §5). So the ring is served like a drum: the pointer sweeps forward
// and, as it passes the write head, the words gathered in an on-chip FIFO are
// written; as it passes the read head, a chunk is read into the host's next
// stream bank. Between the two it seeks with discard pulses; to reach a head
// behind it, the counter is rewound to 0 (the SRAM's enable held low clears
// it, spec 12 section 5.1) and seeks from there, so the ring need not be the
// whole SRAM: it is [RING_BASE, 2^RAW), 2^18 words on the board, a lap of
// 1.05 ms, and the slack of about 100 ms at 2.4M words/s.
//
// The ring is only the overflow: while it holds nothing, the FIFO's words go
// straight into the host's free bank (no lap, so the stream runs as fast as
// the host drains) and the counter waits at the write head. When the host
// holds both banks and the FIFO passes WRITE_URGENT, the FIFO spills into the
// ring, and from then on every word goes through the ring until it is empty
// again (order is kept: the FIFO only ever holds words newer than the ring's).
// With a backlog the counter waits at the read head, filling each bank the
// host frees. It leaves for the write head when the host holds both banks and
// the FIFO has a burst's worth (the host then has 1.7 ms of words to drain at
// the bus's rate, more than the way round the ring), or when the FIFO, plus
// what the fastest stream brings on the way, reaches TRIP_AT. So the host
// always has words to drain, and a backlog drains at the bus's rate less the
// stream's. The counter keeps to the head it set out for until it gets there:
// the other head, a rewind away, can look nearer on the way, and going back
// and forth reached neither.
//
// Burst rules from spec 12 §5.2: a write burst begins with 16 discarded words
// (so each burst is laid down as 16 junk words then its data, and a
// descriptor records the data's place and length); the first 16 words of a
// fresh read burst are unreliable (so a fresh read starts 16 words early,
// exactly over the burst's junk words); a word offered when the counter is P
// is stored at P+2. Each burst is at most a host bank and is read back whole
// by one fresh read; a gap after it keeps the next burst's read start ahead
// of the counter, so consecutive bursts are read with short seeks.
//
// Clocks: the control, the FIFO and the descriptor RAMs run on hclk (the
// PLL's 125 MHz half clock, in phase with clk): block RAM cannot run at
// 250 MHz (4.2 ns minimum period). Only thin register stages run on clk,
// moving words in pairs: the transport's read words are paired for hclk, and
// write pairs from hclk are offered a word at a time (the transport pulses K2
// only for a taken word, so a gap in a write burst is harmless, as in a
// decimated record). Everything is counted in pairs: bursts, chunks and junk
// are even, and a lone input word waits in the FIFO for its partner. The two
// clocks are related, so the crossings are plain timed paths: what one side
// reads of the other was registered at least a clock before.
//
// Bursts read from the ring fill the host's banks back to back (a bank is
// published when full): a burst is read when it fits in the current bank and,
// if free, the next; a partly filled bank is sealed (published) before the
// counter leaves the read head, and before words go the direct way, whose
// chunks fill one bank each and carry the seal. A word that finds the input
// FIFO full raises fault (sticky): loss is never silent. All of this runs
// only while active; inactive, the transport is free.
//
// With onchip set (ADR-STREAM-RING) the record keeps the SRAM as its ring
// and the drum never commands the transport: only the direct path runs, so
// the stream's slack is the FIFO and the host's two banks, and a FIFO that
// would spill raises fault instead.
// TRLC-LINKS: REQ-SDS-035
module stream_drum #(parameter AW=19,WF_AW=12,DESC_AW=8,BANK_AW=10,
 parameter WF_PAIRS=1<<(WF_AW-1),    // FIFO depth in pairs (any size the block RAM allows)
 parameter BANK_P=1<<BANK_AW,        // packets in a host bank (stream_banks.BANK_P)
 parameter RD_SKEW=1,                // read words arrive this many pulses late (board: 1)
 parameter SEG=8192,                 // longest seek between decisions (33 us)
 parameter WRITE_AT=512,             // FIFO words that ask for a bank, or a burst at the write head
 parameter WRITE_URGENT=3072,        // FIFO words that spill into the empty ring while the host holds both banks
 parameter TRIP_AT=3584,             // FIFO words, with those due on the way, that send the counter to the write head
 parameter PART_MIN=64,              // free bank pairs worth a partial read before a trip
 parameter AGE_CYCLES=2097152,      // oldest buffered pair: 16.8 ms of hclk
 parameter RAW=AW-1,                 // the ring's words: [RING_BASE, 2^RAW) of the SRAM
 parameter PROJ_SH=7)(               // the way's pulses per input pair at the fastest stream (2^7: 3.9M words/s)
 input clk,active,
 input onchip,                       // static while active: the direct path only, no transport
 input in_valid,input [31:0] in_data,
 // sram_transport (CONTINUOUS_ONLY), clk
 output reg cmd=0,output reg cmd_read=0,output reg cmd_discard=0,output reg cmd_continue=0,
 output reg rewind=0,                // holds the SRAM's enable (G1) low: its counter goes back to 0
 output reg [AW:0] cmd_count=0,
 input t_ready,t_write_ready,t_done,
 output [31:0] wdata,output wvalid,output reg wstop=0,
 input [31:0] rdata,input rvalid,
 input [AW-1:0] position,
 output reg fault=0,
 output [3:0] status,                // sticky: input overrun, read-pair overrun, FIFO full (the fault's sources); and a ring backlog
 // hclk: control, and stream_banks
 input hclk,
 input bank_ready,                   // stream_banks.cur_ready: the bank to fill is free and empty
 input bank_next_free,               // stream_banks.packet_ready: the other bank is free
 output reg packet_valid=0,output reg [63:0] packet_data=0,output reg packet_single=0,output reg packet_seal=0
);
 localparam [AW:0] RING=1<<RAW;
 // The ring starts past the counter's 0 (a write is offered two words
 // before its address), and a burst starts only where its largest span
 // fits below the ring's end.
 localparam [AW-1:0] RING_BASE=2;
 localparam CHUNK_W=2*(1<<BANK_AW);  // BANK_P's bound: no burst is larger
 localparam GAP=4;                   // words between bursts (ring state below)
 localparam [AW-1:0] LAST_START=RING-(CHUNK_W+16+GAP);
 localparam CHUNK=2*BANK_P;          // words in a bank
 localparam PW=WF_AW-1;              // FIFO address width, in pairs

 // =================== clk: the transport's side ===================
 (* preserve *) reg act_c=0;
 // Input words to hclk: an 8-word register FIFO (the decimators can deliver
 // a few words clocks apart; hclk takes one a clock).
 reg [31:0] iq[0:7];reg [3:0] iq_wp=0;reg in_over=0;
 reg [3:0] iq_rp=0;                  // hclk
 // Commands: hclk toggles h_cmd_t with the fields set; the pulse follows
 // three clocks on (top registers the count a clock before it is used).
 reg h_cmd_t=0,h_read=0,h_discard=0,h_continue=0;reg [AW:0] h_count=0; // hclk
 reg h_rew=0;                        // hclk: the enable held low
 reg cmd_t_q=0,cmd_seen=0,cmd_go=0;
 // Write pairs from hclk: a 2-entry register FIFO (a small fetch mux at
 // 250 MHz; a gap in a write burst costs only time).
 reg [63:0] wq[0:1];reg [2:0] wq_wp=0;reg h_wend=0; // hclk
 // The offer is all registers: write_ready, once up, falls only after our
 // wstop, so it is sampled (wr_q). A word is offered at most every other
 // clock (w_ph): fetching it (fp, a word index) is then a short step, and
 // half rate is still far beyond any stream's input.
 reg [2:0] wq_wp_c=0;reg [3:0] fp=0;
 reg w_ok=0,w_ph=0,wr_q=0;reg [31:0] w_data=0;
 wire [2:0] wq_rp=fp[3:1];           // pairs fetched: free for hclk
 assign wvalid=w_ok;
 assign wdata=w_data;
 wire f_av=wq_wp_c!=fp[3:1];
 wire [31:0] f_word=fp[0] ? wq[fp[1]][63:32] : wq[fp[1]][31:0];
 reg in_full=0;
 // Read words, paired for hclk: a 4-entry register FIFO.
 reg [63:0] rq[0:3];reg [2:0] rq_wp=0,rq_rp_c=0;reg [31:0] r_low=0,rd_q=0;reg r_half=0,r_over=0,rv_q=0,rd_own=0;
 reg [3:0] iq_rp_c=0;
 reg [2:0] rq_rp=0;                  // hclk
 reg done_t=0;                       // toggles on each transport done
 reg h_fault=0;                      // hclk
 always @(posedge clk)begin
  act_c<=active;
  // Input.
  if(in_valid)iq[iq_wp[2:0]]<=in_data;
  if(!act_c)begin iq_wp<=0;in_over<=0;end
  else if(in_valid)begin
   if(in_full)in_over<=1; // hclk fell behind: say so
   else iq_wp<=iq_wp+1'b1;
  end
  // Commands.
  cmd_t_q<=h_cmd_t;cmd_seen<=cmd_t_q;cmd_go<=act_c && cmd_t_q!=cmd_seen;cmd<=cmd_go;
  cmd_read<=h_read;cmd_discard<=h_discard;cmd_continue<=h_continue;cmd_count<=h_count;
  // The enable low clears the SRAM's counter and the transport's position
  // (spec 12 section 5.1); discard pulses are issued meanwhile, so a counter
  // that clears on a pulse is cleared too.
  rewind<=act_c && h_rew;
  // Write words: offered while one is held (w_ok is for the next clock).
  // hclk's pointers, registered here first (crossing paths stay short).
  wq_wp_c<=wq_wp;iq_rp_c<=iq_rp;rq_rp_c<=rq_rp;
  // A clock behind iq_wp, with room for a word arriving meanwhile.
  in_full<=iq_wp-iq_rp_c>=4'd6;
  wr_q<=t_write_ready;w_ph<=!w_ph;w_ok<=0;
  if(!w_ph)begin
   w_data<=f_word;
   if(f_av && wr_q && act_c)begin fp<=fp+1'b1;w_ok<=1;end
  end
  wstop<=act_c && h_wend && wq_wp_c==fp[3:1] && !fp[0] && !w_ok;
  if(!act_c)begin fp<=0;w_ok<=0;end
  // Read words: pair consecutive words (every read is an even count).
  // (registered first: read_valid has a wide fanout). Only the drum's own
  // reads: the transport is the record's whenever the drum is not commanding
  // it (ring mode, or before and after a stream), and its read words are not
  // the drum's to take (they would fill the read-pair FIFO, which then
  // reports an overrun).
  if(!act_c || t_done)rd_own<=0;else if(cmd && cmd_read && !cmd_discard)rd_own<=1;
  rv_q<=rvalid && rd_own;rd_q<=rdata;
  if(rv_q && r_half)rq[rq_wp[1:0]]<={rd_q,r_low};
  if(rv_q && !r_half)r_low<=rd_q;
  if(!act_c || cmd)begin r_half<=0;if(!act_c)begin rq_wp<=0;r_over<=0;end end
  else if(rv_q)begin
   r_half<=!r_half;
   // hclk takes a pair each clock; rq_rp_c lags its pointer by a clock, so
   // the difference reads one more than the pairs held: only a full FIFO
   // (four pairs held, one more arriving) is an overrun.
   if(r_half)begin rq_wp<=rq_wp+1'b1;if(rq_wp-rq_rp_c>=3'd4)r_over<=1;end
  end
  if(t_done)done_t<=!done_t;
  fault<=in_over || r_over || h_fault;
 end

 // =================== hclk: control ===================
 (* preserve *) reg act=0;
 reg done_q=0,done_seen=0,ready_q=0;reg [AW-1:0] pos_q=0;
 reg [2:0] wq_rp_h=0,rq_wp_h=0;reg [3:0] iq_wp_h=0; // clk's pointers, registered here first
 // Input FIFO, in pairs, read show-ahead (wf_q is the head pair).
 // Indices wrap at WF_PAIRS; the level counts pairs in, less pairs out.
 reg [63:0] wf[0:WF_PAIRS-1];
 reg [PW-1:0] wf_wr=0,wf_rd=0;reg [PW:0] wf_level=0;reg wf_in_q=0,wf_pop_q=0;
 reg [31:0] in_lo=0;reg in_have=0;
 reg wf_push=0;reg [63:0] wf_in=0;
 reg [63:0] wf_q=0;
 wire wf_pop;
 wire rd_wrap=wf_rd==WF_PAIRS-1;
 wire [PW-1:0] wf_rd_next=!wf_pop ? wf_rd : rd_wrap ? 1'b0 : wf_rd+1'b1;
 always @(posedge hclk)begin
  if(wf_push)wf[wf_wr]<=wf_in;
  wf_q<=wf[wf_rd_next];
 end
 reg [15:0] age=0;reg [7:0] age_pre=0;reg age_tick=0,age_clr=0; // age in 256-clock ticks
 // Descriptors.
 reg [AW-1:0] dsc_addr[0:(1<<DESC_AW)-1];reg [AW:0] dsc_len[0:(1<<DESC_AW)-1];
 reg [DESC_AW:0] dsc_wr=0,dsc_rd=0;
 wire dsc_empty=dsc_wr==dsc_rd;
 reg dsc_full=0;wire [DESC_AW:0] dsc_n=dsc_wr-dsc_rd;
 reg dsc_push=0;reg [AW-1:0] dsc_push_addr=0;reg [AW:0] dsc_push_len=0;
 reg [AW-1:0] dsc_r_addr=0,dsc_q_addr=0;reg [AW:0] dsc_r_len=0,dsc_q_len=0; // the head descriptor
 always @(posedge hclk)begin
  if(dsc_push)begin dsc_addr[dsc_wr[DESC_AW-1:0]]<=dsc_push_addr;dsc_len[dsc_wr[DESC_AW-1:0]]<=dsc_push_len;end
  dsc_r_addr<=dsc_addr[dsc_rd[DESC_AW-1:0]];dsc_r_len<=dsc_len[dsc_rd[DESC_AW-1:0]];
  dsc_q_addr<=dsc_r_addr;dsc_q_len<=dsc_r_len; // the RAM's output, registered (timing)
 end
 // Ring state. Each burst is laid down as 16 junk words, its data, and GAP
 // spare words, and is read back whole by one fresh read (at most a bank):
 // with the board's read skew a continued read loses a word (the previous
 // read's extra word is its first), so the drum never continues a read. The
 // gap keeps the next burst's read start ahead of where a read leaves the
 // counter, so reading burst after burst needs only a short seek.
 //
 // Seeks go at most SEG pulses between decisions, so a bank freed meanwhile
 // is used at once.
 reg [AW-1:0] whead=0;               // where the next burst's junk words go
 // The head burst's junk less the write head; its borrow says the head is
 // behind the write head (the ring's data does not wrap).
 wire [AW:0] hj_w={1'b0,dsc_q_addr-5'd16}-{1'b0,whead};
 // Control.
 localparam S_IDLE=0,S_SEEK=1,S_DIRECT=2,S_ISS=3,S_WRITE=4,S_WDONE=5,S_READ=6,S_RDONE=7,S_REW=8,S_REWW=9;
 localparam K_SEEK=0,K_WRITE=1,K_READ=2,K_DIRECT=3,K_REWIND=4;
 reg [3:0] st=S_IDLE;reg [2:0] d_kind=0;reg [AW-1:0] seek_cnt=0;reg [4:0] rew_wait=0;
 reg [PW:0] burst_p=0,push_left=0;reg [3:0] junk_left=0; // write burst, in pairs
 reg [AW:0] burst_span=0;            // its ring words: junk, data and gap (S_WRITE runs clocks)
 reg [AW-1:0] pairs_left=0;reg [3:0] drop_p=0;           // read, in pairs
 wire done_new=done_q!=done_seen;
 wire wq_room=(wq_wp-wq_rp_h)<3'd2;
 assign wf_pop=push_left!=0 && (st==S_DIRECT || st==S_WRITE && junk_left==0 && wq_room);
 // Decision pipeline: the operands change only between transport
 // operations, so the drum decides after a few settled idle clocks.
 reg [AW-1:0] p1_w_target=0,p1_base=0;reg [AW:0] p1_free=0,p1_need=0;reg [PW:0] p1_lvl=0;
 reg p1_due=0,p1_min=0,p1_tail=0,p1_spill=0,p1_empty=0;
 reg [AW:0] p2_dist_w=0,p2_dist_r=0; // the borrow (the head behind the counter) on top
 reg [PW:0] p2_lvl=0;reg p2_room=0,p2_due=0,p2_min=0,p2_tail=0,p2_spill=0,p2_empty=0;
 reg p3_go=0,p3_keep=0,w_more=0,p3_head=0,p3_rhead=0,p3_tread=0;reg [2:0] p3_kind=0;reg [AW-1:0] p3_seek=0;
 reg tripped=0;                      // the partial read since the trip fell due is made
 reg [2:0] settle=0;
 reg oc=0; // constant 0 in the stream image: its logic folds away there
 // Packets in the current bank (published when full, or sealed), and
 // whether the head burst fits in it and, when free, the next.
 reg [BANK_AW-1:0] bfill=0;reg p1_partial=0,p2_partial=0,p3_seal=0;
 reg [BANK_AW+1:0] p1_room=0;reg [AW-1:0] p1_len=0;reg p1_fits=0,p1_part=0;
 wire can_read=!dsc_empty && p1_fits;
 reg backlog=0;
 assign status={backlog,h_fault,r_over,in_over};
 // Words of the head burst already read: a trip that finds the head burst
 // larger than the free bank room reads what fits first, and the rest is read
 // a lap later by its own fresh read (from 16 words early, over words already
 // read). Without it a lap reads only the whole bursts that fit, which with
 // a trip's bursts (a bank, then the rest) is as much as a lap brings.
 reg [AW:0] hoff=0;
 reg [AW-1:0] h_addr=0;reg [AW:0] h_rem=0; // the head burst's unread part, registered (timing)
 // proj is what the stream brings while the counter goes the way to the
 // write head, at the fastest stream the bus carries: a pair every
 // 2^PROJ_SH pulses (a slower stream only trips a little early).
 reg [AW-1:0] proj=0;
 wire [AW:0] trip_lvl=p2_lvl+proj;
 // The trip leaves this much under TRIP_AT: the projection counts the way's
 // pulses, not its commands' overheads, the rewind or the write's half rate,
 // and the FIFO reached 4564 of 4608 words at 2.6M words/s without it.
 localparam TRIP_SLACK=TRIP_AT>1024 ? TRIP_AT-512 : TRIP_AT;
 // Registered (a clock later than the rest of p2: the inputs are settled).
 reg at_w=0,at_r=0,w_first=0,trip=0;
 wire [AW-1:0] seek_w=p2_dist_w[AW-1:0]>SEG ? SEG : p2_dist_w[AW-1:0],seek_r=p2_dist_r[AW-1:0]>SEG ? SEG : p2_dist_r[AW-1:0];
 // A head behind the counter is reached by a rewind and a seek from 0, not
 // by a lap of the whole SRAM: its way is then its address (the p1 targets
 // hold still while the decision settles).
 wire behind_w=p2_dist_w[AW],behind_r=p2_dist_r[AW];
 wire [AW-1:0] way_w=behind_w ? p1_w_target : p2_dist_w[AW-1:0],way_r=behind_r ? p1_base : p2_dist_r[AW-1:0];
 // The way the counter goes is kept until it arrives: a head behind it is a
 // rewind away, and that way can look shorter than going on (the counter
 // went back and forth between the heads and reached neither).
 reg go_wh=0,go_rh=0;                 // on the way to the write head, the read head
 reg w_on=0;                          // the write head ahead of the counter and before the read head
 wire [2:0] go_w=behind_w ? K_REWIND : K_SEEK,go_r=behind_r ? K_REWIND : K_SEEK;
 always @(posedge hclk)begin
  done_q<=done_t;ready_q<=t_ready;pos_q<=position;backlog<=!dsc_empty;
  wq_rp_h<=wq_rp;rq_wp_h<=rq_wp;iq_wp_h<=iq_wp;
  dsc_full<=dsc_n[DESC_AW];          // a sized difference: (1<<DESC_AW) would widen it
  p1_w_target<=whead-2'd2;
  h_addr<=dsc_q_addr+hoff[AW-1:0];h_rem<=dsc_q_len-hoff;
  p1_base<=h_addr-5'd16-RD_SKEW;
  // Free ring: from the write head on to the head burst's junk (all of it
  // while the ring is empty).
  // Its data runs from the head burst's junk to the write head; when that
  // wraps (the head ahead of the write head) the free room is between
  // them, else it is the rest of the ring (a burst always fits there).
  p1_free<=dsc_empty || hj_w[AW] ? RING : {1'b0,hj_w[AW-1:0]};p1_need<={wf_level,1'b0}+7'd64;p1_lvl<=wf_level;
  // A bank goes the direct way at WRITE_AT words while the host keeps the
  // other free; once it holds both, only a full bank (or an aged FIFO): small
  // banks would fill both before the host's first look and spill at once.
  p1_due<=wf_level>=WRITE_AT/2 && bank_next_free || wf_level>=CHUNK/2 || wf_level!=0 && age>=AGE_CYCLES/256;p1_min<=wf_level>=WRITE_AT/2;p1_tail<=wf_level>=WRITE_AT/16;
  p1_spill<=wf_level>=WRITE_URGENT/2;p1_empty<=dsc_empty;
  p1_room<=bfill!=0 || bank_ready ? (CHUNK/2)-bfill+(bank_next_free ? CHUNK/2 : 1'b0) : 1'b0; // nothing while the current bank is the host's
  p1_len<=h_rem>>1;p1_fits<=p1_len<=p1_room;p1_part<=p1_room>=PART_MIN;p1_partial<=bfill!=0;p2_partial<=p1_partial;
  p2_dist_w<={1'b0,p1_w_target}-{1'b0,pos_q};p2_dist_r<={1'b0,p1_base}-{1'b0,pos_q};p2_lvl<=p1_lvl;
  p2_room<=!dsc_full && p1_free>p1_need;p2_due<=p1_due;p2_min<=p1_min;p2_tail<=p1_tail;p2_spill<=p1_spill;p2_empty<=p1_empty;
  // The decision. Empty ring: a due FIFO goes straight to a free bank; the
  // counter waits at the write head and spills there when the host holds
  // both banks. Backlog: read at the read head while banks are free; wait
  // there until a trip is due; the write head, when it comes first, takes
  // the FIFO (a burst of at least WRITE_AT words, and then what came
  // meanwhile, so a trip leaves little for the next lap).
  w_on<=!behind_w && way_w<way_r;proj<=way_w>>PROJ_SH;
  at_w<=p2_dist_w[AW-1:0]==0;at_r<=p2_dist_r[AW-1:0]==0;w_first<=way_w<way_r;trip<=p2_min && trip_lvl>=TRIP_SLACK/2;
  p3_go<=1;p3_kind<=go_r;p3_seek<=seek_r;p3_head<=0;p3_rhead<=0;p3_tread<=0;p3_keep<=0;p3_seal<=p2_partial;
  if(p2_empty)begin
   if(bank_ready && p2_due)p3_kind<=K_DIRECT;
   else if(oc)p3_go<=0;
   else if(!at_w)begin p3_kind<=go_w;p3_seek<=seek_w;end
   else if(!bank_ready && p2_spill && p2_room)p3_kind<=K_WRITE;
   else p3_go<=0;
  end else if(at_r)begin
   // A trip due makes one read of what fits and goes: partial reads one
   // after another kept the counter at the read head while the FIFO filled
   // past the point the trip was planned from. A full bank still reads
   // (the ring must drain when it is nearly full).
   if(can_read)begin p3_kind<=K_READ;p3_seal<=0;p3_tread<=trip;end
   else if(trip && !tripped && !dsc_empty && p1_part)begin p3_kind<=K_READ;p3_seal<=0;p3_tread<=1;end // what fits, then the trip
   // No bank room: the FIFO's burst goes to the write head now, while the
   // host drains its two banks (1.7 ms at the bus's rate, longer than a
   // trip of the ring), rather than when the FIFO must.
   else if(trip || !p1_part && p2_min)begin p3_kind<=go_w;p3_seek<=seek_w;p3_head<=1;end
   else begin p3_go<=0;p3_seal<=0;end
  // A trip due with no bank room, the read head a lap away (behind the
  // counter), goes to the write head now: the read head would read
  // nothing, and the way there and back is a lap on the FIFO.
  end else if(go_wh || trip && !p1_part && behind_r || (go_rh ? w_on : w_first))begin
   p3_keep<=1;
   if(!at_w)begin p3_kind<=go_w;p3_seek<=seek_w;p3_head<=trip && !p1_part && behind_r;end
   else if((p2_min || w_more && p2_tail) && p2_room)p3_kind<=K_WRITE;
   else begin p3_keep<=0;p3_rhead<=1;end // nothing to write: on to the read head
  end else p3_seal<=0;               // on to the next burst
 end
 always @(posedge hclk)begin
  act<=active;oc<=onchip;
  dsc_push<=0;packet_valid<=0;packet_seal<=0;packet_single<=0;
  // Input words, from clk, paired into the FIFO.
  wf_push<=0;
  if(iq_rp!=iq_wp_h)begin
   iq_rp<=iq_rp+1'b1;
   if(in_have)begin wf_push<=1;wf_in<={iq[iq_rp[2:0]],in_lo};in_have<=0;end
   else begin in_lo<=iq[iq_rp[2:0]];in_have<=1;end
  end
  // wf_level runs a clock behind: "full" keeps two pairs spare.
  if(wf_push)begin
   if(wf_level>=WF_PAIRS-2)h_fault<=1; // full: a pair is lost, and the host is told
   else wf_wr<=wf_wr==WF_PAIRS-1 ? 1'b0 : wf_wr+1'b1;
  end
  wf_rd<=wf_rd_next;
  // A clock behind the pointers, as before: in and out are registered.
  wf_in_q<=wf_push && wf_level<WF_PAIRS-2;wf_pop_q<=wf_pop;
  wf_level<=wf_level+wf_in_q-wf_pop_q;
  burst_span<={burst_p,1'b0}+5'd16+GAP;
  age_pre<=age_pre+1'b1;age_tick<=&age_pre;age_clr<=0;
  if(wf_level==0 || age_clr)age<=0;else if(age_tick && !age[15])age<=age+1'b1;
  // On chip the transport is the record's: its readiness and its dones are
  // not the drum's to wait for.
  if(st==S_IDLE && (ready_q && !done_new || oc))begin if(settle!=7)settle<=settle+1'b1;end else settle<=0;
  // Pairs read from the ring, from clk (the read's odd extra word never
  // completes a pair).
  if(st==S_READ && rq_rp!=rq_wp_h)begin
   rq_rp<=rq_rp+1'b1;pairs_left<=pairs_left-1'b1;
   if(drop_p!=0)drop_p<=drop_p-1'b1;
   else begin packet_valid<=1;packet_data<=rq[rq_rp[1:0]];bfill<=bfill==BANK_P-1 ? 1'b0 : bfill+1'b1;end
  end
  if(!act)begin
   st<=S_IDLE;h_wend<=0;h_fault<=0;w_more<=0;bfill<=0;hoff<=0;wf_wr<=0;wf_rd<=0;wf_level<=0;wf_in_q<=0;wf_pop_q<=0;in_have<=0;iq_rp<=0;wq_wp<=0;rq_rp<=0;
   dsc_wr<=0;dsc_rd<=0;done_seen<=done_q;
   // The counter starts at the write head when that is in the ring.
   go_wh<=0;go_rh<=0;tripped<=0;
   whead<=pos_q+2'd2>=RING_BASE && pos_q+2'd2<=LAST_START ? pos_q+2'd2 : RING_BASE;h_rew<=0;
  end else case(st)
   S_IDLE:if(settle==7 && p3_seal)begin
    packet_seal<=1;bfill<=0;settle<=0; // publish the partial bank, then decide again
   end else if(settle==7 && p3_go)begin
    d_kind<=p3_kind;seek_cnt<=p3_seek;st<=S_ISS;
    if(p3_head)go_wh<=1;else if(at_w || p3_kind==K_READ)go_wh<=0; // arrived (or reading again)
    if(p3_tread)tripped<=1;else if(p3_kind==K_WRITE || p3_head)tripped<=0;
    if(p3_rhead)go_rh<=1;else if(at_r || p3_head || p3_kind==K_READ || p3_kind==K_WRITE)go_rh<=0;
    if(!p3_keep)w_more<=0;
   end
   S_SEEK:if(done_new)begin done_seen<=done_q;st<=S_IDLE;end // and decide again
   S_REW:if(done_new)begin done_seen<=done_q;h_rew<=0;rew_wait<=0;st<=S_REWW;end
   S_REWW:begin                      // the enable back up before the next pulse
    rew_wait<=rew_wait+1'b1;
    if(rew_wait==3)st<=S_IDLE;     // the transport waits 15 clocks before its next pulse
   end
   S_ISS:begin                       // load the command and toggle it to clk
    h_cmd_t<=!h_cmd_t;h_continue<=0;h_read<=1;h_discard<=0;
    case(d_kind)
     K_SEEK:begin h_discard<=1;h_count<=seek_cnt;st<=S_SEEK;end
     K_REWIND:begin h_discard<=1;h_count<=4;h_rew<=1;st<=S_REW;end
     K_WRITE:begin
      // At most a bank's worth: a burst is read back by one read.
      h_read<=0;h_count<=0;st<=S_WRITE;
      burst_p<=wf_level>CHUNK/2 ? CHUNK/2 : wf_level;push_left<=wf_level>CHUNK/2 ? CHUNK/2 : wf_level;junk_left<=8;
     end
     K_DIRECT:begin                  // the FIFO into the free bank, sealed: no transport
      h_cmd_t<=h_cmd_t;st<=S_DIRECT;
      push_left<=wf_level>CHUNK/2 ? CHUNK/2 : wf_level;
     end
     default:begin                   // K_READ: from 16 (+skew) words early, over the burst's junk
      // The rest of the head burst, or the free bank room of it.
      if(p1_fits)begin
       dsc_rd<=dsc_rd+1'b1;hoff<=0;
       h_count<=h_rem+5'd16+RD_SKEW;pairs_left<=(h_rem+5'd16)>>1;
      end else begin
       hoff<=hoff+{p1_room,1'b0};
       h_count<={p1_room,1'b0}+5'd16+RD_SKEW;pairs_left<=p1_room+4'd8;
      end
      drop_p<=8;st<=S_READ;
     end
    endcase
   end
   S_WRITE:begin
    // 8 junk pairs, then the burst, into clk's write FIFO.
    if(wq_room && (junk_left!=0 || push_left!=0))begin
     wq[wq_wp[0]]<=junk_left!=0 ? 64'd0 : wf_q;wq_wp<=wq_wp+1'b1;
     if(junk_left!=0)junk_left<=junk_left-1'b1;else push_left<=push_left-1'b1;
    end
    if(junk_left==0 && push_left==0)begin
     h_wend<=1;st<=S_WDONE;w_more<=burst_p>=WRITE_AT/2; // one tail burst after a full one
     dsc_push<=1;dsc_push_addr<=whead+5'd16;dsc_push_len<={burst_p,1'b0};
     whead<=whead+burst_span[AW-1:0];age_clr<=1;
    end
   end
   S_DIRECT:begin
    if(push_left!=0)begin packet_valid<=1;packet_data<=wf_q;packet_seal<=push_left==1;push_left<=push_left-1'b1;end
    else begin age_clr<=1;st<=S_IDLE;end
   end
   S_WDONE:if(done_new)begin done_seen<=done_q;h_wend<=0;st<=S_IDLE;end
   S_READ:if(pairs_left==0)st<=S_RDONE;
   S_RDONE:if(done_new)begin done_seen<=done_q;st<=S_IDLE;end
  endcase
  if(dsc_push)dsc_wr<=dsc_wr+1'b1; // the RAM block writes at the old index this same clock
  // A write head past the last start (where the largest burst still fits
  // below the ring's end) goes back to the ring's start, while the burst's
  // write ends (no decision is taken meanwhile).
  if(act && st==S_WDONE && whead>LAST_START)whead<=RING_BASE;
 end
endmodule
