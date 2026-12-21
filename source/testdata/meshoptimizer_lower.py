# Regenerates testdata/meshoptimizer_lowered.cpp from the upstream
# zeux/meshoptimizer v0.22 sources (meshoptimizer.h, indexgenerator.cpp,
# vcacheoptimizer.cpp). Usage:
#   python3 meshoptimizer_lower.py <upstream-src-dir> <out.cpp>
# Defaults point at the scratch corpus used during development.
import pathlib, re, sys

SRC = pathlib.Path(sys.argv[1]) if len(sys.argv) > 1 else pathlib.Path("/tmp/opencode/corpus/mesh2/src")
OUT = pathlib.Path(sys.argv[2]) if len(sys.argv) > 2 else pathlib.Path(__file__).with_name("meshoptimizer_lowered.cpp")

def strip_ns(text):
    text = re.sub(r'namespace\s+meshopt\s*\{', '', text)
    text = re.sub(r'\}\s*// namespace meshopt', '', text)
    text = re.sub(r'using namespace meshopt;', '', text)
    text = re.sub(r'\bmeshopt::', '', text)
    text = re.sub(r'#include "meshoptimizer.h"', '', text)
    return text

def lower_common(text):
    # casts
    text = re.sub(r'\bstatic_cast<([^>]+)>\(([^()]*)\)', r'((\1)(\2))', text)
    text = re.sub(r'\breinterpret_cast<([^>]+)>\(([^()]*)\)', r'((\1)(\2))', text)
    text = re.sub(r'\bconst_cast<([^>]+)>\(([^()]*)\)', r'((\1)(\2))', text)
    # allocator class -> dummy intptr_t
    text = text.replace("meshopt_Allocator& allocator", "intptr_t allocator")
    text = re.sub(r'\bmeshopt_Allocator allocator;', 'intptr_t allocator = 0;', text)
    # allocator.allocate<T>(expr) -> ((T*)malloc((expr)*sizeof(T)))
    def alloc_repl(m):
        t, expr = m.group(1), m.group(2)
        return f"(({t}*)malloc(({expr}) * sizeof({t})))"
    text = re.sub(r'allocator\.allocate<([^>]+)>\(([^()]*(?:\([^()]*\))?[^()]*)\)', alloc_repl, text)
    text = re.sub(r'allocator\.deallocate\(([^()]*(?:\([^()]*\))?[^()]*)\)', r'free(\1)', text)
    return text

hdr = (SRC/"meshoptimizer.h").read_text()

# ---------- indexgenerator ----------
ig = (SRC/"indexgenerator.cpp").read_text()
ig = strip_ns(ig)
ig = lower_common(ig)

# Replace the three hasher struct definitions (with methods) by
# field-only structs + free hash/equal functions.
start = ig.index("struct VertexHasher")
end = ig.index("static size_t hashBuckets")
hashers = r'''
struct VertexHasher
{
	const unsigned char* vertices;
	size_t vertex_size;
	size_t vertex_stride;
};

static size_t VertexHasher_hash(const VertexHasher* self, unsigned int index)
{
	return hashUpdate4(0, self->vertices + index * self->vertex_stride, self->vertex_size);
}

static bool VertexHasher_equal(const VertexHasher* self, unsigned int lhs, unsigned int rhs)
{
	return memcmp(self->vertices + lhs * self->vertex_stride, self->vertices + rhs * self->vertex_stride, self->vertex_size) == 0;
}

struct VertexStreamHasher
{
	const meshopt_Stream* streams;
	size_t stream_count;
};

static size_t VertexStreamHasher_hash(const VertexStreamHasher* self, unsigned int index)
{
	unsigned int h = 0;

	for (size_t i = 0; i < self->stream_count; ++i)
	{
		const meshopt_Stream* s = &self->streams[i];
		const unsigned char* data = (const unsigned char*)(s->data);

		h = hashUpdate4(h, data + index * s->stride, s->size);
	}

	return h;
}

static bool VertexStreamHasher_equal(const VertexStreamHasher* self, unsigned int lhs, unsigned int rhs)
{
	for (size_t i = 0; i < self->stream_count; ++i)
	{
		const meshopt_Stream* s = &self->streams[i];
		const unsigned char* data = (const unsigned char*)(s->data);

		if (memcmp(data + lhs * s->stride, data + rhs * s->stride, s->size) != 0)
			return false;
	}

	return true;
}

struct EdgeHasher
{
	const unsigned int* remap;
};

static size_t EdgeHasher_hash(const EdgeHasher* self, unsigned long long edge)
{
	unsigned int e0 = (unsigned int)(edge >> 32);
	unsigned int e1 = (unsigned int)(edge);

	unsigned int h1 = self->remap[e0];
	unsigned int h2 = self->remap[e1];

	const unsigned int m = 0x5bd1e995;

	// MurmurHash64B finalizer
	h1 ^= h2 >> 18;
	h1 *= m;
	h2 ^= h1 >> 22;
	h2 *= m;
	h1 ^= h2 >> 17;
	h1 *= m;
	h2 ^= h1 >> 19;
	h2 *= m;

	return h2;
}

static bool EdgeHasher_equal(const EdgeHasher* self, unsigned long long lhs, unsigned long long rhs)
{
	unsigned int l0 = (unsigned int)(lhs >> 32);
	unsigned int l1 = (unsigned int)(lhs);

	unsigned int r0 = (unsigned int)(rhs >> 32);
	unsigned int r1 = (unsigned int)(rhs);

	return self->remap[l0] == self->remap[r0] && self->remap[l1] == self->remap[r1];
}

'''
ig = ig[:start] + hashers + ig[end:]

# hashLookup template -> three concrete clones; delete template def.
start = ig.index("template <typename T, typename Hash>")
end = ig.index("static void buildPositionRemap")
def hashlookup_clone(t, hname):
    return f'''
static {t}* hashLookup_{t}_{hname}({t}* table, size_t buckets, const {hname}* hash, {t} key, {t} empty)
{{
	assert(buckets > 0);
	assert((buckets & (buckets - 1)) == 0);

	size_t hashmod = buckets - 1;
	size_t bucket = {hname}_hash(hash, key) & hashmod;

	for (size_t probe = 0; probe <= hashmod; ++probe)
	{{
		{t}* item = &table[bucket];

		if (*item == empty)
			return item;

		if ({hname}_equal(hash, *item, key))
			return item;

		// hash collision, quadratic probing
		bucket = (bucket + probe + 1) & hashmod;
	}}

	assert(false && "Hash table is full"); // unreachable
	return NULL;
}}

'''
clones = (hashlookup_clone("unsigned int", "VertexHasher")
        + hashlookup_clone("unsigned int", "VertexStreamHasher")
        + hashlookup_clone("unsigned long long", "EdgeHasher"))
ig = ig[:start] + clones + ig[end:]

# remapVertices template -> five concrete clones; delete template def.
start = ig.index("template <size_t BlockSize>")
end = ig.index("size_t meshopt_generateVertexRemap(")
def remap_clone(bs):
    return f'''
static void remapVertices_{bs}(void* destination, const void* vertices, size_t vertex_count, size_t vertex_size, const unsigned int* remap)
{{
	size_t block_size = {"vertex_size" if bs == 0 else str(bs)};
	assert(block_size == vertex_size);

	for (size_t i = 0; i < vertex_count; ++i)
		if (remap[i] != ~0u)
		{{
			assert(remap[i] < vertex_count);
			memcpy((unsigned char*)(destination) + remap[i] * block_size, (const unsigned char*)(vertices) + i * block_size, block_size);
		}}
}}

'''
ig = ig[:start] + "".join(remap_clone(b) for b in (0,4,8,12,16)) + ig[end:]

# call-site rewrites, in file order.
def repl_nth(text, old, new, nth):
    idx = -1
    for _ in range(nth + 1):
        idx = text.index(old, idx + 1)
    return text[:idx] + new + text[idx+len(old):]

HL = "hashLookup(table, table_size, hasher, index, ~0u)"
ig = repl_nth(ig, HL, "hashLookup_unsigned int_VertexHasher(table, table_size, &hasher, index, ~0u)", 0)
ig = repl_nth(ig, HL, "hashLookup_unsigned int_VertexStreamHasher(table, table_size, &hasher, index, ~0u)", 0)
ig = repl_nth(ig, HL, "hashLookup_unsigned int_VertexHasher(table, table_size, &hasher, index, ~0u)", 0)
ig = repl_nth(ig, HL, "hashLookup_unsigned int_VertexStreamHasher(table, table_size, &hasher, index, ~0u)", 0)
ig = ig.replace("hashLookup(vertex_table, vertex_table_size, vertex_hasher, index, ~0u)",
                "hashLookup_unsigned int_VertexHasher(vertex_table, vertex_table_size, &vertex_hasher, index, ~0u)")
ig = ig.replace("hashLookup(edge_table, edge_table_size, edge_hasher, edge, ~0ull)",
                "hashLookup_unsigned long long_EdgeHasher(edge_table, edge_table_size, &edge_hasher, edge, ~0ull)")
for bs in (4, 8, 12, 16, 0):
    ig = ig.replace(f"remapVertices<{bs}>(", f"remapVertices_{bs}(")
# function name mangling for clones: names with spaces in C identifiers are
# invalid; use short tags instead.
ig = ig.replace("hashLookup_unsigned int_VertexHasher", "hashLookup_u32_VertexHasher")
ig = ig.replace("hashLookup_unsigned int_VertexStreamHasher", "hashLookup_u32_VertexStreamHasher")
ig = ig.replace("hashLookup_unsigned long long_EdgeHasher", "hashLookup_u64_EdgeHasher")
ig = ig.replace("hashLookup_unsigned int_VertexHasher", "hashLookup_u32_VertexHasher")

# ---------- header: drop StorageT operator-new template definitions ----------
hdr = re.sub(r'template <typename T>\nvoid\* \(MESHOPTIMIZER_ALLOC_CALLCONV\* meshopt_Allocator::StorageT<T>::allocate\)\(size_t\) = operator new;\n', '', hdr)
hdr = re.sub(r'template <typename T>\nvoid \(MESHOPTIMIZER_ALLOC_CALLCONV\* meshopt_Allocator::StorageT<T>::deallocate\)\(void\*\) = operator delete;\n', '', hdr)

# ---------- vcacheoptimizer ----------
vc = (SRC/"vcacheoptimizer.cpp").read_text()
vc = strip_ns(vc)
vc = lower_common(vc)

# Reference parameters -> pointer parameters with explicit deref in the
# body (scoped to each function so caller locals are untouched).
def ref_to_ptr(text, marker, old_sig, new_sig, body_fn):
    start = text.index(marker)
    brace = text.index('{', start)
    end = text.index('\n}\n', brace)
    seg = text[start:end]
    seg = seg.replace(old_sig, new_sig)
    b2 = seg.index('{')
    seg = seg[:b2+1] + body_fn(seg[b2+1:])
    return text[:start] + seg + text[end:]

def deref_words(names):
    def f(body):
        for nm in names:
            body = re.sub(r'\b' + nm + r'\b', '(*' + nm + ')', body)
        return body
    return f

vc = ref_to_ptr(vc, "static void buildTriangleAdjacency(",
                "TriangleAdjacency& adjacency", "TriangleAdjacency* adjacency",
                lambda b: b.replace("adjacency.", "adjacency->"))
vc = ref_to_ptr(vc, "static unsigned int getNextVertexDeadEnd(",
                "unsigned int& dead_end_top", "unsigned int* dead_end_top",
                deref_words(["dead_end_top", "input_cursor"]))
vc = vc.replace("static unsigned int getNextVertexDeadEnd(const unsigned int* dead_end, unsigned int* dead_end_top, unsigned int& input_cursor,",
                "static unsigned int getNextVertexDeadEnd(const unsigned int* dead_end, unsigned int* dead_end_top, unsigned int* input_cursor,")
vc = ref_to_ptr(vc, "static unsigned int getNextTriangleDeadEnd(",
                "unsigned int& input_cursor", "unsigned int* input_cursor",
                deref_words(["input_cursor"]))
# call sites pass addresses now
vc = vc.replace("buildTriangleAdjacency(adjacency,", "buildTriangleAdjacency(&adjacency,")
vc = vc.replace("getNextTriangleDeadEnd(input_cursor,", "getNextTriangleDeadEnd(&input_cursor,")
vc = vc.replace("getNextVertexDeadEnd(&dead_end[0], dead_end_top, input_cursor,",
                "getNextVertexDeadEnd(&dead_end[0], &dead_end_top, &input_cursor,")

# ---------- simplifier ----------
sm = (SRC/"simplifier.cpp").read_text()
sm = strip_ns(sm)

# Nested EdgeAdjacency::Edge -> hoisted EdgeAdjacency_Edge (before
# lower_common so allocate<EdgeAdjacency::Edge> rewrites cleanly).
sm = sm.replace("EdgeAdjacency::Edge", "EdgeAdjacency_Edge")
sm = sm.replace("""struct EdgeAdjacency
{
	struct Edge
	{
		unsigned int next;
		unsigned int prev;
	};

	unsigned int* offsets;
	Edge* data;
};""",
"""struct EdgeAdjacency_Edge
{
	unsigned int next;
	unsigned int prev;
};

struct EdgeAdjacency
{
	unsigned int* offsets;
	EdgeAdjacency_Edge* data;
};""")

sm = lower_common(sm)

# Hasher structs with methods -> field-only structs + free functions.
start = sm.index("struct PositionHasher")
end = sm.index("static size_t hashBuckets2")
pos_hashers = r'''
struct PositionHasher
{
	const float* vertex_positions;
	size_t vertex_stride_float;
	const unsigned int* sparse_remap;
};

static size_t PositionHasher_hash(const PositionHasher* self, unsigned int index)
{
	unsigned int ri = self->sparse_remap ? self->sparse_remap[index] : index;
	const unsigned int* key = (const unsigned int*)(self->vertex_positions + ri * self->vertex_stride_float);

	// scramble bits to make sure that integer coordinates have entropy in lower bits
	unsigned int x = key[0] ^ (key[0] >> 17);
	unsigned int y = key[1] ^ (key[1] >> 17);
	unsigned int z = key[2] ^ (key[2] >> 17);

	// Optimized Spatial Hashing for Collision Detection of Deformable Objects
	return (x * 73856093) ^ (y * 19349663) ^ (z * 83492791);
}

static bool PositionHasher_equal(const PositionHasher* self, unsigned int lhs, unsigned int rhs)
{
	unsigned int li = self->sparse_remap ? self->sparse_remap[lhs] : lhs;
	unsigned int ri = self->sparse_remap ? self->sparse_remap[rhs] : rhs;

	return memcmp(self->vertex_positions + li * self->vertex_stride_float, self->vertex_positions + ri * self->vertex_stride_float, sizeof(float) * 3) == 0;
}

struct RemapHasher
{
	unsigned int* remap;
};

static size_t RemapHasher_hash(const RemapHasher* self, unsigned int id)
{
	return id * 0x5bd1e995;
}

static bool RemapHasher_equal(const RemapHasher* self, unsigned int lhs, unsigned int rhs)
{
	return self->remap[lhs] == rhs;
}

'''
# Cell/Id/Triangle hashers are emitted here too (before the
# hashLookup2 clones that reference them); their original region is
# deleted below.
pos_hashers += r'''

struct CellHasher
{
	const unsigned int* vertex_ids;
};

static size_t CellHasher_hash(const CellHasher* self, unsigned int i)
{
	unsigned int h = self->vertex_ids[i];

	// MurmurHash2 finalizer
	h ^= h >> 13;
	h *= 0x5bd1e995;
	h ^= h >> 15;
	return h;
}

static bool CellHasher_equal(const CellHasher* self, unsigned int lhs, unsigned int rhs)
{
	return self->vertex_ids[lhs] == self->vertex_ids[rhs];
}

struct IdHasher
{
};

static size_t IdHasher_hash(const IdHasher* self, unsigned int id)
{
	unsigned int h = id;

	// MurmurHash2 finalizer
	h ^= h >> 13;
	h *= 0x5bd1e995;
	h ^= h >> 15;
	return h;
}

static bool IdHasher_equal(const IdHasher* self, unsigned int lhs, unsigned int rhs)
{
	return lhs == rhs;
}

struct TriangleHasher
{
	const unsigned int* indices;
};

static size_t TriangleHasher_hash(const TriangleHasher* self, unsigned int i)
{
	const unsigned int* tri = self->indices + i * 3;

	// Optimized Spatial Hashing for Collision Detection of Deformable Objects
	return (tri[0] * 73856093) ^ (tri[1] * 19349663) ^ (tri[2] * 83492791);
}

static bool TriangleHasher_equal(const TriangleHasher* self, unsigned int lhs, unsigned int rhs)
{
	const unsigned int* lt = self->indices + lhs * 3;
	const unsigned int* rt = self->indices + rhs * 3;

	return lt[0] == rt[0] && lt[1] == rt[1] && lt[2] == rt[2];
}

'''
sm = sm[:start] + pos_hashers + sm[end:]
# Delete the original Cell/Id/Triangle definitions (now emitted early).
anchor = sm.index("static size_t hashBuckets2")
start = sm.index("struct CellHasher", anchor)
end = sm.index("static void computeVertexIds")
sm = sm[:start] + sm[end:]

# hashLookup2 template -> five u32 clones; call sites take &hasher.
start = sm.index("template <typename T, typename Hash>")
end = sm.index("static void buildPositionRemap")
def hashlookup2_clone(hname):
    return f'''
static unsigned int* hashLookup2_u32_{hname}(unsigned int* table, size_t buckets, const {hname}* hash, unsigned int key, unsigned int empty)
{{
	assert(buckets > 0);
	assert((buckets & (buckets - 1)) == 0);

	size_t hashmod = buckets - 1;
	size_t bucket = {hname}_hash(hash, key) & hashmod;

	for (size_t probe = 0; probe <= hashmod; ++probe)
	{{
		unsigned int* item = &table[bucket];

		if (*item == empty)
			return item;

		if ({hname}_equal(hash, *item, key))
			return item;

		// hash collision, quadratic probing
		bucket = (bucket + probe + 1) & hashmod;
	}}

	assert(false && "Hash table is full"); // unreachable
	return NULL;
}}

'''
sm = sm[:start] + "".join(hashlookup2_clone(h) for h in ("PositionHasher", "RemapHasher", "CellHasher", "IdHasher", "TriangleHasher")) + sm[end:]
sm = sm.replace("hashLookup2(table, table_size, hasher, index, ~0u)",
                "hashLookup2_u32_PositionHasher(table, table_size, &hasher, index, ~0u)")
sm = sm.replace("hashLookup2(revremap, revremap_size, hasher, index, ~0u)",
                "hashLookup2_u32_RemapHasher(revremap, revremap_size, &hasher, index, ~0u)")
sm = sm.replace("hashLookup2(table, table_size, hasher, unsigned(i), ~0u)",
                "hashLookup2_u32_CellHasher(table, table_size, &hasher, unsigned(i), ~0u)")
sm = sm.replace("hashLookup2(table, table_size, hasher, id, ~0u)",
                "hashLookup2_u32_IdHasher(table, table_size, &hasher, id, ~0u)")
sm = sm.replace("hashLookup2(tritable, tritable_size, hasher, unsigned(result), ~0u)",
                "hashLookup2_u32_TriangleHasher(tritable, tritable_size, &hasher, unsigned(result), ~0u)")
# lower_common already rewrote functional casts: `unsigned(i)` forms.
sm = sm.replace("hashLookup2(table, table_size, hasher, ((unsigned)(i)), ~0u)",
                "hashLookup2_u32_CellHasher(table, table_size, &hasher, ((unsigned)(i)), ~0u)")
sm = sm.replace("hashLookup2(tritable, tritable_size, hasher, ((unsigned)(result)), ~0u)",
                "hashLookup2_u32_TriangleHasher(tritable, tritable_size, &hasher, ((unsigned)(result)), ~0u)")

# Name collision with indexgenerator's buildPositionRemap.
sm = sm.replace("buildPositionRemap(", "buildPositionRemapS(")

# Default argument on rescalePositions: drop it, patch 4-arg calls.
sm = sm.replace("const unsigned int* sparse_remap = NULL)", "const unsigned int* sparse_remap)")
sm = sm.replace("rescalePositions(vertex_positions, vertex_positions_data, vertex_count, vertex_positions_stride);",
                "rescalePositions(vertex_positions, vertex_positions_data, vertex_count, vertex_positions_stride, NULL);")
sm = sm.replace("rescalePositions(NULL, vertex_positions, vertex_count, vertex_positions_stride);",
                "rescalePositions(NULL, vertex_positions, vertex_count, vertex_positions_stride, NULL);")

# Collapse punning union (bidi/error/errorui share storage) -> the
# u32 storage field plus memcpy bitcast helpers.
sm = sm.replace("""	union
	{
		unsigned int bidi;
		float error;
		unsigned int errorui;
	};""",
"""	unsigned int errorui;""")
sm = sm.replace("""static float normalize(Vector3& v)""",
"""static float collapse_u2f(unsigned int u) { float f; memcpy(&f, &u, sizeof(float)); return f; }
static unsigned int collapse_f2u(float f) { unsigned int u; memcpy(&u, &f, sizeof(unsigned int)); return u; }

static float normalize(Vector3& v)""")
sm = sm.replace("Collapse c = {e0, e1, {/* bidi= */ 0}};", "Collapse c = {e0, e1, 0};")
sm = sm.replace("c.error = ei <= ej ? ei : ej;", "c.errorui = collapse_f2u(ei <= ej ? ei : ej);")
sm = sm.replace("collapses[collapse_order[edge_collapse_goal]].error",
                "collapse_u2f(collapses[collapse_order[edge_collapse_goal]].errorui)")
sm = re.sub(r"collapses\[([^\]]+)\]\.error\b(?<!ui)", r"collapse_u2f(collapses[\1].errorui)", sm)
sm = re.sub(r"\bc\.error\b(?!ui)", "collapse_u2f(c.errorui)", sm)
sm = sm.replace("c.bidi", "c.errorui")

# Overloads: quadricError (2-arg) -> quadricErrorQ; the 5-arg
# attribute form keeps the name quadricError.
sm = sm.replace("static float quadricError(const Quadric& Q, const Vector3& v)",
                "static float quadricErrorQ(const Quadric& Q, const Vector3& v)")
sm = sm.replace("quadricError(vertex_quadrics[", "quadricErrorQ(vertex_quadrics[")
sm = sm.replace("quadricError(cell_quadrics[", "quadricErrorQ(cell_quadrics[")

# Overloads: quadricAdd (2-arg Quadric) -> quadricAddQ; the
# QuadricGrad 3-arg form keeps the name quadricAdd.
sm = sm.replace("quadricAdd(&attribute_gradients[", "\x00QG\x00")
sm = sm.replace("quadricAdd(", "quadricAddQ(")
sm = sm.replace("\x00QG\x00", "quadricAdd(&attribute_gradients[")
sm = sm.replace("static void quadricAddQ(QuadricGrad* G,", "static void quadricAdd(QuadricGrad* G,")

# fillCellRemap overload (reservoir form) -> fillCellRemapR.
sm = sm.replace("fillCellRemap(unsigned int* cell_remap, float* cell_errors, size_t cell_count, const unsigned int* vertex_cells, const Reservoir* cell_reservoirs,",
                "fillCellRemapR(unsigned int* cell_remap, float* cell_errors, size_t cell_count, const unsigned int* vertex_cells, const Reservoir* cell_reservoirs,")

def arrow_words(names):
    def f(body):
        for nm in names:
            body = re.sub(r'\b' + nm + r'\.', nm + '->', body)
        return body
    return f

# Reference parameters -> pointer parameters (segment-scoped).
sm = ref_to_ptr(sm, "static void prepareEdgeAdjacency(",
                "EdgeAdjacency& adjacency", "EdgeAdjacency* adjacency",
                arrow_words(["adjacency"]))
sm = ref_to_ptr(sm, "static void updateEdgeAdjacency(",
                "EdgeAdjacency& adjacency", "EdgeAdjacency* adjacency",
                arrow_words(["adjacency"]))
sm = ref_to_ptr(sm, "static bool hasEdge(",
                "const EdgeAdjacency& adjacency", "const EdgeAdjacency* adjacency",
                arrow_words(["adjacency"]))
sm = ref_to_ptr(sm, "static void classifyVertices(",
                "const EdgeAdjacency& adjacency", "const EdgeAdjacency* adjacency",
                arrow_words(["adjacency"]))
sm = ref_to_ptr(sm, "static float normalize(",
                "Vector3& v", "Vector3* v",
                arrow_words(["v"]))
sm = ref_to_ptr(sm, "static void quadricAddQ(Quadric& Q,",
                "Quadric& Q", "Quadric* Q",
                arrow_words(["Q"]))
sm = ref_to_ptr(sm, "static void quadricAddQ(Quadric* Q,",
                "const Quadric& R", "const Quadric* R",
                arrow_words(["R"]))
sm = ref_to_ptr(sm, "static float quadricEval(",
                "const Quadric& Q", "const Quadric* Q",
                arrow_words(["Q"]))
sm = ref_to_ptr(sm, "static float quadricEval(",
                "const Vector3& v", "const Vector3* v",
                arrow_words(["v"]))
sm = ref_to_ptr(sm, "static float quadricErrorQ(const Quadric& Q, const Vector3& v)",
                "const Quadric& Q", "const Quadric* Q",
                arrow_words(["Q"]))
sm = ref_to_ptr(sm, "static float quadricErrorQ(const Quadric* Q, const Vector3& v)",
                "const Vector3& v", "const Vector3* v",
                arrow_words(["v"]))
sm = ref_to_ptr(sm, "static float quadricError(const Quadric& Q, const QuadricGrad* G,",
                "const Quadric& Q", "const Quadric* Q",
                arrow_words(["Q"]))
sm = ref_to_ptr(sm, "static float quadricError(const Quadric* Q, const QuadricGrad* G,",
                "const Vector3& v", "const Vector3* v",
                arrow_words(["v"]))
for fn in ("quadricFromPlane", "quadricFromTriangle(", "quadricFromTriangleEdge", "quadricFromAttributes"):
    sm = ref_to_ptr(sm, "static void " + fn if "(" in fn else "static void " + fn + "(",
                    "Quadric& Q", "Quadric* Q",
                    arrow_words(["Q"]))
sm = sm.replace("memset(&Q, 0, sizeof(Quadric));", "memset(Q, 0, sizeof(Quadric));")
for fn in ("quadricFromTriangle(", "quadricFromTriangleEdge", "quadricFromAttributes"):
    marker = "static void " + fn if "(" in fn else "static void " + fn + "("
    for pn in ("p0", "p1", "p2"):
        sm = ref_to_ptr(sm, marker, f"const Vector3& {pn}", f"const Vector3* {pn}", arrow_words([pn]))
sm = ref_to_ptr(sm, "static bool hasTriangleFlip(",
                "const Vector3& a", "const Vector3* a",
                arrow_words(["a"]))
sm = ref_to_ptr(sm, "static bool hasTriangleFlip(",
                "const Vector3& b", "const Vector3* b",
                arrow_words(["b"]))
sm = ref_to_ptr(sm, "static bool hasTriangleFlip(",
                "const Vector3& c", "const Vector3* c",
                arrow_words(["c"]))
sm = ref_to_ptr(sm, "static bool hasTriangleFlip(",
                "const Vector3& d", "const Vector3* d",
                arrow_words(["d"]))
sm = ref_to_ptr(sm, "static bool hasTriangleFlips(",
                "const EdgeAdjacency& adjacency", "const EdgeAdjacency* adjacency",
                arrow_words(["adjacency"]))
sm = ref_to_ptr(sm, "static size_t boundEdgeCollapses(",
                "const EdgeAdjacency& adjacency", "const EdgeAdjacency* adjacency",
                arrow_words(["adjacency"]))
sm = ref_to_ptr(sm, "static size_t performEdgeCollapses(",
                "const EdgeAdjacency& adjacency", "const EdgeAdjacency* adjacency",
                arrow_words(["adjacency"]))
sm = ref_to_ptr(sm, "static size_t performEdgeCollapses(",
                "float& result_error", "float* result_error",
                deref_words(["result_error"]))
sm = ref_to_ptr(sm, "static void updateQuadrics(",
                "float& vertex_error", "float* vertex_error",
                deref_words(["vertex_error"]))
sm = ref_to_ptr(sm, "static size_t pruneComponents(",
                "float& nexterror", "float* nexterror",
                deref_words(["nexterror"]))

# Local reference variables -> pointers (segment-scoped).
sm = ref_to_ptr(sm, "static void quadricFromAttributes(",
                "const Vector3& v0 = p10;", "const Vector3* v0 = &p10;",
                arrow_words(["v0"]))
sm = ref_to_ptr(sm, "static void quadricFromAttributes(",
                "const Vector3& v1 = p20;", "const Vector3* v1 = &p20;",
                arrow_words(["v1"]))
sm = ref_to_ptr(sm, "static bool hasTriangleFlips(",
                "const Vector3& v0 = vertex_positions[i0];", "const Vector3* v0 = &vertex_positions[i0];",
                arrow_words(["v0"]))
sm = ref_to_ptr(sm, "static bool hasTriangleFlips(",
                "const Vector3& v1 = vertex_positions[i1];", "const Vector3* v1 = &vertex_positions[i1];",
                arrow_words(["v1"]))
sm = ref_to_ptr(sm, "static void computeVertexIds(",
                "const Vector3& v = vertex_positions[i];", "const Vector3* v = &vertex_positions[i];",
                arrow_words(["v"]))
sm = ref_to_ptr(sm, "static void fillCellReservoirs(",
                "const Vector3& v = vertex_positions[i];", "const Vector3* v = &vertex_positions[i];",
                arrow_words(["v"]))
sm = ref_to_ptr(sm, "static void fillCellReservoirs(",
                "Reservoir& r = cell_reservoirs[cell];", "Reservoir* r = &cell_reservoirs[cell];",
                arrow_words(["r"]))
sm = ref_to_ptr(sm, "static void fillCellReservoirs(",
                "Reservoir& r = cell_reservoirs[i];", "Reservoir* r = &cell_reservoirs[i];",
                arrow_words(["r"]))
sm = ref_to_ptr(sm, "static void fillCellRemapR(",
                "const Vector3& v = vertex_positions[i];", "const Vector3* v = &vertex_positions[i];",
                arrow_words(["v"]))
sm = ref_to_ptr(sm, "static void fillCellRemapR(",
                "const Reservoir& r = cell_reservoirs[cell];", "const Reservoir* r = &cell_reservoirs[cell];",
                arrow_words(["r"]))

# Local Collapse& references -> pointers (segment-scoped).
sm = ref_to_ptr(sm, "static void rankEdgeCollapses(",
                "Collapse& c = collapses[i];", "Collapse* c = &collapses[i];",
                arrow_words(["c"]))
sm = ref_to_ptr(sm, "static size_t performEdgeCollapses(",
                "const Collapse& c = collapses[collapse_order[i]];", "const Collapse* c = &collapses[collapse_order[i]];",
                arrow_words(["c"]))

# Call sites now pass addresses for value arguments.
for old, new in [
    ("prepareEdgeAdjacency(adjacency,", "prepareEdgeAdjacency(&adjacency,"),
    ("updateEdgeAdjacency(adjacency,", "updateEdgeAdjacency(&adjacency,"),
    ("classifyVertices(vertex_kind, loop, loopback, vertex_count, adjacency,", "classifyVertices(vertex_kind, loop, loopback, vertex_count, &adjacency,"),
    ("classifyVertices(result, loop, loopback, vertex_count, adjacency,", "classifyVertices(result, loop, loopback, vertex_count, &adjacency,"),
    ("quadricFromTriangleEdge(Q,", "quadricFromTriangleEdge(&Q,"),
    ("boundEdgeCollapses(adjacency,", "boundEdgeCollapses(&adjacency,"),
    ("normalize(normal)", "normalize(&normal)"),
    ("normalize(perp)", "normalize(&perp)"),
    ("quadricFromTriangle(Q,", "quadricFromTriangle(&Q,"),
    ("quadricFromAttributes(QA,", "quadricFromAttributes(&QA,"),
    ("quadricAddQ(vertex_quadrics[", "quadricAddQ(&vertex_quadrics["),
    ("quadricAddQ(attribute_quadrics[", "quadricAddQ(&attribute_quadrics["),
    ("quadricAddQ(cell_quadrics[", "quadricAddQ(&cell_quadrics["),
    ("quadricAddQ(&vertex_quadrics[remap[i0]], Q)", "quadricAddQ(&vertex_quadrics[remap[i0]], &Q)"),
    ("quadricAddQ(&vertex_quadrics[remap[i1]], Q)", "quadricAddQ(&vertex_quadrics[remap[i1]], &Q)"),
    ("quadricAddQ(&vertex_quadrics[remap[i2]], Q)", "quadricAddQ(&vertex_quadrics[remap[i2]], &Q)"),
    ("quadricAddQ(&attribute_quadrics[i0], QA)", "quadricAddQ(&attribute_quadrics[i0], &QA)"),
    ("quadricAddQ(&attribute_quadrics[i1], QA)", "quadricAddQ(&attribute_quadrics[i1], &QA)"),
    ("quadricAddQ(&attribute_quadrics[i2], QA)", "quadricAddQ(&attribute_quadrics[i2], &QA)"),
    ("quadricAddQ(&cell_quadrics[c0], Q)", "quadricAddQ(&cell_quadrics[c0], &Q)"),
    ("quadricAddQ(&cell_quadrics[c1], Q)", "quadricAddQ(&cell_quadrics[c1], &Q)"),
    ("quadricAddQ(&cell_quadrics[c2], Q)", "quadricAddQ(&cell_quadrics[c2], &Q)"),
    ("quadricAddQ(&vertex_quadrics[r1], vertex_quadrics[r0])", "quadricAddQ(&vertex_quadrics[r1], &vertex_quadrics[r0])"),
    ("quadricAddQ(&attribute_quadrics[i1], attribute_quadrics[i0])", "quadricAddQ(&attribute_quadrics[i1], &attribute_quadrics[i0])"),
    ("quadricErrorQ(vertex_quadrics[remap[i0]], vertex_positions[i1])", "quadricErrorQ(&vertex_quadrics[remap[i0]], &vertex_positions[i1])"),
    ("quadricErrorQ(vertex_quadrics[remap[j0]], vertex_positions[j1])", "quadricErrorQ(&vertex_quadrics[remap[j0]], &vertex_positions[j1])"),
    ("quadricError(attribute_quadrics[i0], &attribute_gradients[i0 * attribute_count], attribute_count, vertex_positions[i1],", "quadricError(&attribute_quadrics[i0], &attribute_gradients[i0 * attribute_count], attribute_count, &vertex_positions[i1],"),
    ("quadricError(attribute_quadrics[j0], &attribute_gradients[j0 * attribute_count], attribute_count, vertex_positions[j1],", "quadricError(&attribute_quadrics[j0], &attribute_gradients[j0 * attribute_count], attribute_count, &vertex_positions[j1],"),
    ("quadricErrorQ(vertex_quadrics[r0], vertex_positions[r1])", "quadricErrorQ(&vertex_quadrics[r0], &vertex_positions[r1])"),
    ("quadricErrorQ(cell_quadrics[cell], vertex_positions[i])", "quadricErrorQ(&cell_quadrics[cell], &vertex_positions[i])"),
    ("hasTriangleFlip(vertex_positions[a], vertex_positions[b], v0, v1)", "hasTriangleFlip(&vertex_positions[a], &vertex_positions[b], v0, v1)"),
    ("error_limit, result_error);", "error_limit, &result_error);"),
    ("remap, vertex_error);", "remap, &vertex_error);"),
    ("component_count, vertex_error, component_nexterror);", "component_count, vertex_error, &component_nexterror);"),
    ("component_count, component_cutoff, component_nexterror);", "component_count, component_cutoff, &component_nexterror);"),
    ("vertex_positions, adjacency, triangle_collapse_goal", "vertex_positions, &adjacency, triangle_collapse_goal"),
    ("quadricFromTriangle(&Q, vertex_positions[i0], vertex_positions[i1], vertex_positions[i2],", "quadricFromTriangle(&Q, &vertex_positions[i0], &vertex_positions[i1], &vertex_positions[i2],"),
    ("quadricFromTriangleEdge(&Q, vertex_positions[i0], vertex_positions[i1], vertex_positions[i2],", "quadricFromTriangleEdge(&Q, &vertex_positions[i0], &vertex_positions[i1], &vertex_positions[i2],"),
    ("quadricFromAttributes(&QA, G, vertex_positions[i0], vertex_positions[i1], vertex_positions[i2],", "quadricFromAttributes(&QA, G, &vertex_positions[i0], &vertex_positions[i1], &vertex_positions[i2],"),
]:
    sm = sm.replace(old, new)

# fillCellRemapR call sites (reservoir form in simplifyPoints).
sm = sm.replace("fillCellRemap(cell_remap, cell_errors, cell_count, vertex_cells, cell_reservoirs,",
                "fillCellRemapR(cell_remap, cell_errors, cell_count, vertex_cells, cell_reservoirs,")

# ---------- remaining files: quantization, analyzers, spatialorder,
# stripifier, overdraw, indexcodec, vertexcodec, clusterizer,
# vertexfilter ----------

def simple_lower(name):
    t = (SRC/name).read_text()
    t = strip_ns(t)
    t = lower_common(t)
    return t

quant = simple_lower("quantization.cpp")
vcache_an = simple_lower("vcacheanalyzer.cpp")
vfetch_an = simple_lower("vfetchanalyzer.cpp")
# cache[kCacheSize / kCacheLine]: literal dimension for the converter.
vfetch_an = vfetch_an.replace("size_t cache[kCacheSize / kCacheLine] = {};",
                              "size_t cache[2048] = {};")
spatial = simple_lower("spatialorder.cpp")
stripifier = simple_lower("stripifier.cpp")

# overdrawanalyzer: float& out-params -> pointers.
od_an = simple_lower("overdrawanalyzer.cpp")
od_an = ref_to_ptr(od_an, "static float computeDepthGradients(",
                   "float& dzdx", "float* dzdx", deref_words(["dzdx"]))
od_an = ref_to_ptr(od_an, "static float computeDepthGradients(",
                   "float& dzdy", "float* dzdy", deref_words(["dzdy"]))
od_an = od_an.replace("computeDepthGradients(dzdx, dzdy,", "computeDepthGradients(&dzdx, &dzdy,")
od_an = od_an.replace("computeDepthGradients(DZx, DZy,", "computeDepthGradients(&DZx, &DZy,")

# overdrawoptimizer: unsigned int& timestamp -> pointer.
od_opt = simple_lower("overdrawoptimizer.cpp")
od_opt = ref_to_ptr(od_opt, "static unsigned int updateCache(",
                    "unsigned int& timestamp", "unsigned int* timestamp",
                    deref_words(["timestamp"]))
od_opt = od_opt.replace("updateCache(a, b, c, cache_size, cache_timestamps, timestamp)",
                        "updateCache(a, b, c, cache_size, cache_timestamps, &timestamp)")
od_opt = od_opt.replace("&cache_timestamps[0], timestamp)", "&cache_timestamps[0], &timestamp)")

# indexcodec: u8*& cursor params -> u8**, size_t& offset -> size_t*,
# pushVertexFifo default arg removed.
ic = simple_lower("indexcodec.cpp")
# Array typedefs decay inconsistently through the converter; use
# concrete malloc'd flat arrays instead.
ic = ic.replace("typedef unsigned int VertexFifo[16];", "")
ic = ic.replace("typedef unsigned int EdgeFifo[16][2];", "")
ic = ic.replace("VertexFifo fifo", "unsigned int* fifo")
ic = ic.replace("EdgeFifo fifo", "unsigned int* fifo")
ic = ic.replace("EdgeFifo edgefifo;", "unsigned int* edgefifo = (unsigned int*)malloc(32 * sizeof(unsigned int));")
ic = ic.replace("VertexFifo vertexfifo;", "unsigned int* vertexfifo = (unsigned int*)malloc(16 * sizeof(unsigned int));")
ic = ic.replace("memset(edgefifo, -1, sizeof(edgefifo));", "memset(edgefifo, -1, 32 * sizeof(unsigned int));")
ic = ic.replace("memset(vertexfifo, -1, sizeof(vertexfifo));", "memset(vertexfifo, -1, 16 * sizeof(unsigned int));")
ic = re.sub(r'fifo\[([^\]]+)\]\[0\]', r'fifo[(\1) * 2]', ic)
ic = re.sub(r'fifo\[([^\]]+)\]\[1\]', r'fifo[(\1) * 2 + 1]', ic)
ic = ic.replace("unsigned char*& data", "unsigned char** data")
ic = ic.replace("const unsigned char*& data", "const unsigned char** data")
ic = ref_to_ptr(ic, "static void pushEdgeFifo(",
                "size_t& offset", "size_t* offset", deref_words(["offset"]))
ic = ref_to_ptr(ic, "static void pushVertexFifo(",
                "size_t& offset", "size_t* offset", deref_words(["offset"]))
ic = ic.replace("int cond = 1)", "int cond)")
ic = ic.replace("pushVertexFifo(vertexfifo, v, stream->vertexfifo_offset);",
                "pushVertexFifo(vertexfifo, v, stream->vertexfifo_offset, 1);")
ic = ic.replace("pushVertexFifo(vertexfifo, v, offset);",
                "pushVertexFifo(vertexfifo, v, offset, 1);")
# cursor call sites: encode/decode take &cursor now
ic = re.sub(r'encodeVByte\((\w+),', r'encodeVByte(&\1,', ic)
ic = re.sub(r'encodeIndex\((\w+),', r'encodeIndex(&\1,', ic)
ic = re.sub(r'decodeVByte\((\w+)\)', r'decodeVByte(&\1)', ic)
ic = re.sub(r'decodeIndex\((\w+),', r'decodeIndex(&\1,', ic)
ic = ic.replace("pushEdgeFifo(edgefifo, a, b, stream->edgefifo_offset);",
                "pushEdgeFifo(edgefifo, a, b, &stream->edgefifo_offset);")
ic = ic.replace("pushVertexFifo(vertexfifo, v, &stream->vertexfifo_offset, 1);",
                "pushVertexFifo(vertexfifo, v, &stream->vertexfifo_offset, 1);")
# fifo call sites use plain locals (vertexfifooffset / edgefifooffset)
ic = re.sub(r'pushVertexFifo\((vertexfifo, \w+, )vertexfifooffset\)', r'pushVertexFifo(\1&vertexfifooffset, 1)', ic)
ic = re.sub(r'pushVertexFifo\((vertexfifo, \w+, )vertexfifooffset, (\w+)\)', r'pushVertexFifo(\1&vertexfifooffset, \2)', ic)
ic = re.sub(r'pushEdgeFifo\((edgefifo, \w+, \w+, )edgefifooffset\)', r'pushEdgeFifo(\1&edgefifooffset)', ic)
# internal forwarding between ptr-ified helpers keeps the u8** value
ic = ic.replace("encodeVByte(&data, v);", "encodeVByte(data, v);")
ic = ic.replace("decodeVByte(&data);", "decodeVByte(data);")

def seg_replace(text, marker, old, new):
    start = text.index(marker)
    end = text.index("\n}\n", start)
    seg = text[start:end].replace(old, new)
    return text[:start] + seg + text[end:]

# cursor deref-inc inside the two VByte helpers only: *data++ on u8*&
# meant dereference-then-advance-cursor; on u8** it must dereference
# first: *(*data)++ (other *data++ sites use plain u8* locals).
ic = seg_replace(ic, "static void encodeVByte(", "*data++", "*(*data)++")
ic = seg_replace(ic, "static unsigned int decodeVByte(", "*data++", "*(*data)++")
# decodeIndexSequence's local cursor needs & at its decodeVByte call.
ic = seg_replace(ic, "int meshopt_decodeIndexSequence(", "decodeVByte(data)", "decodeVByte(&data)")
# fifo call with parenthesized cond expression
ic = ic.replace("pushVertexFifo(vertexfifo, b, vertexfifooffset, (feb == 0) | (feb == 15));",
                "pushVertexFifo(vertexfifo, b, &vertexfifooffset, (feb == 0) | (feb == 15));")
ic = ic.replace("pushVertexFifo(vertexfifo, c, vertexfifooffset, (fec == 0) | (fec == 15));",
                "pushVertexFifo(vertexfifo, c, &vertexfifooffset, (fec == 0) | (fec == 15));")

vc_codec = simple_lower("vertexcodec.cpp")
# Global-scope function-call initializers have no Ahoy form; the
# tables/cpuid only feed SIMD decode paths (stubbed), and the bool
# is only asserted on.
vc_codec = vc_codec.replace("static bool gDecodeBytesGroupInitialized = decodeBytesGroupBuildTables();",
                            "static bool gDecodeBytesGroupInitialized = true;")
vc_codec = vc_codec.replace("static unsigned int cpuid = getCpuFeatures();",
                            "static unsigned int cpuid = 0;")

# clusterizer: reference params -> pointers.
cl = simple_lower("clusterizer.cpp")
# KDNode's anonymous union {float split; unsigned int index;} is used
# disjointly (leaf nodes read index, branch nodes read split, selected
# by axis==3): flatten to plain fields (the converter drops anonymous
# union member fields).
cl = cl.replace("""	union
	{
		float split;
		unsigned int index;
	};""",
"""	float split;
	unsigned int index;""")
cl = ref_to_ptr(cl, "static void buildTriangleAdjacency(",
                "TriangleAdjacency2& adjacency", "TriangleAdjacency2* adjacency",
                arrow_words(["adjacency"]))
cl = ref_to_ptr(cl, "static Cone getMeshletCone(",
                "const Cone& acc", "const Cone* acc", arrow_words(["acc"]))
cl = ref_to_ptr(cl, "static void finishMeshlet(",
                "meshopt_Meshlet& meshlet", "meshopt_Meshlet* meshlet",
                arrow_words(["meshlet"]))
cl = ref_to_ptr(cl, "static bool appendMeshlet(",
                "meshopt_Meshlet& meshlet", "meshopt_Meshlet* meshlet",
                arrow_words(["meshlet"]))
cl = ref_to_ptr(cl, "static unsigned int getNeighborTriangle(",
                "const TriangleAdjacency2& adjacency", "const TriangleAdjacency2* adjacency",
                arrow_words(["adjacency"]))
cl = ref_to_ptr(cl, "static unsigned int getNeighborTriangle(",
                "const meshopt_Meshlet& meshlet", "const meshopt_Meshlet* meshlet",
                arrow_words(["meshlet"]))
cl = ref_to_ptr(cl, "static void kdtreeNearest(",
                "unsigned int& result", "unsigned int* result", deref_words(["result"]))
cl = ref_to_ptr(cl, "static void kdtreeNearest(",
                "float& limit", "float* limit", deref_words(["limit"]))
# clusterizer local refs: KDNode& result/tail/node -> pointers.
cl = ref_to_ptr(cl, "static size_t kdtreeBuildLeaf(",
                "KDNode& result = nodes[offset];", "KDNode* result = &nodes[offset];",
                arrow_words(["result"]))
cl = ref_to_ptr(cl, "static size_t kdtreeBuildLeaf(",
                "KDNode& tail = nodes[offset + i];", "KDNode* tail = &nodes[offset + i];",
                arrow_words(["tail"]))
cl = ref_to_ptr(cl, "static size_t kdtreeBuild(",
                "KDNode& result = nodes[offset];", "KDNode* result = &nodes[offset];",
                arrow_words(["result"]))
cl = ref_to_ptr(cl, "static void kdtreeNearest(",
                "const KDNode& node = nodes[root];", "const KDNode* node = &nodes[root];",
                arrow_words(["node"]))
cl = ref_to_ptr(cl, "static unsigned int getNeighborTriangle(",
                "const Cone& tri_cone = triangles[triangle];", "const Cone* tri_cone = &triangles[triangle];",
                arrow_words(["tri_cone"]))
for old, new in [
    ("buildTriangleAdjacency(adjacency,", "buildTriangleAdjacency(&adjacency,"),
    ("getMeshletCone(cone,", "getMeshletCone(&cone,"),
    ("getMeshletCone(acc,", "getMeshletCone(&acc,"),
    ("finishMeshlet(meshlet,", "finishMeshlet(&meshlet,"),
    ("appendMeshlet(meshlet,", "appendMeshlet(&meshlet,"),
    ("getNeighborTriangle(meshlet,", "getNeighborTriangle(&meshlet,"),
    ("kdtreeNearest(nodes, root, points, stride, emitted_flags, position, result, limit);",
     "kdtreeNearest(nodes, root, points, stride, emitted_flags, position, &result, &limit);"),
    ("kdtreeNearest(nodes, left, points, stride, emitted_flags, position, result, limit);",
     "kdtreeNearest(nodes, left, points, stride, emitted_flags, position, &result, &limit);"),
    ("kdtreeNearest(nodes, right, points, stride, emitted_flags, position, result, limit);",
     "kdtreeNearest(nodes, right, points, stride, emitted_flags, position, &result, &limit);"),
    ("kdtreeNearest(nodes, 0, &triangles[0].px, sizeof(Cone) / sizeof(float), emitted_flags, position, index, limit);",
     "kdtreeNearest(nodes, 0, &triangles[0].px, sizeof(Cone) / sizeof(float), emitted_flags, position, &index, &limit);"),
    ("Cone result = acc;", "Cone result = *acc;"),
    ("meshlets[meshlet_offset] = meshlet;", "meshlets[meshlet_offset] = *meshlet;"),
    ("getMeshletCone(meshlet_cone_acc,", "getMeshletCone(&meshlet_cone_acc,"),
    ("meshlet_vertices, indices, adjacency, triangles,", "meshlet_vertices, indices, &adjacency, triangles,"),
]:
    cl = cl.replace(old, new)

# Byte-element local references (unsigned char& av = used[a]) ->
# pointers with lane reads/stores.
def seg_re(text, marker, pat, repl):
    start = text.index(marker)
    end = text.index("\n}\n", start)
    seg = re.sub(pat, repl, text[start:end])
    return text[:start] + seg + text[end:]

cl = ref_to_ptr(cl, "static bool appendMeshlet(",
                "unsigned char& av = used[a];", "unsigned char* av = &used[a];", lambda b: b)
cl = ref_to_ptr(cl, "static bool appendMeshlet(",
                "unsigned char& bv = used[b];", "unsigned char* bv = &used[b];", lambda b: b)
cl = ref_to_ptr(cl, "static bool appendMeshlet(",
                "unsigned char& cv = used[c];", "unsigned char* cv = &used[c];", lambda b: b)
cl = seg_re(cl, "static bool appendMeshlet(", r'\b(av|bv|cv) == 0xff', r'*\1 == 0xff')
cl = seg_re(cl, "static bool appendMeshlet(", r'\b(av|bv|cv) = \(unsigned char\)meshlet->vertex_count;', r'*\1 = (unsigned char)meshlet->vertex_count;')
cl = seg_re(cl, "static bool appendMeshlet(", r'= (av|bv|cv);', r'= *\1;')
cl = ref_to_ptr(cl, "void meshopt_optimizeMeshlet(",
                "unsigned char& r = remap[indices[i]];", "unsigned char* r = &remap[indices[i]];", lambda b: b)
cl = seg_re(cl, "void meshopt_optimizeMeshlet(", r'\br == 0xff', r'*r == 0xff')
cl = seg_re(cl, "void meshopt_optimizeMeshlet(", r'\br = \(unsigned char\)\(vertex_offset\);', r'*r = (unsigned char)(vertex_offset);')
cl = seg_re(cl, "void meshopt_optimizeMeshlet(", r'indices\[i\] = r;', r'indices[i] = *r;')

# finishMeshlet forwarding inside appendMeshlet already passes the
# (now pointer) meshlet parameter unchanged; recursive kdtreeNearest
# calls inside kdtreeNearest likewise pass result/limit pointers.
cl = seg_replace(cl, "static bool appendMeshlet(", "finishMeshlet(&meshlet,", "finishMeshlet(meshlet,")
cl = seg_replace(cl, "static void kdtreeNearest(", "(*result), (*limit)", "result, limit")

# vertexfilter: scalar decodeFilterOct<T> template -> two clones.
vf = simple_lower("vertexfilter.cpp")
vf_start = vf.index("template <typename T>\nstatic void decodeFilterOct")
vf_end = vf.index("\n}\n", vf_start) + 3
tmpl_body = vf[vf_start:vf_end]
def vf_clone(tname, suffix, tval):
    body = tmpl_body
    body = body.replace("template <typename T>\nstatic void decodeFilterOct(T* data, size_t count)",
                        f"static void decodeFilterOct{suffix}({tname}* data, size_t count)")
    body = body.replace("sizeof(T) * 8", f"{tval} * 8")
    body = body.replace("T(xf)", f"(({tname})(xf))")
    body = body.replace("T(yf)", f"(({tname})(yf))")
    body = body.replace("T(zf)", f"(({tname})(zf))")
    return body
vf = vf[:vf_start] + vf_clone("signed char", "_s8", "1") + "\n" + vf_clone("short", "_s16", "2") + vf[vf_end:]
vf = vf.replace("decodeFilterOct(static_cast<signed char*>(buffer), count);",
                "decodeFilterOct_s8(static_cast<signed char*>(buffer), count);")
# lower_common already rewrote the casts; handle both spellings.
vf = vf.replace("decodeFilterOct(((signed char*)(buffer)), count);",
                "decodeFilterOct_s8(((signed char*)(buffer)), count);")
vf = vf.replace("decodeFilterOct(static_cast<short*>(buffer), count);",
                "decodeFilterOct_s16(static_cast<short*>(buffer), count);")
vf = vf.replace("decodeFilterOct(((short*)(buffer)), count);",
                "decodeFilterOct_s16(((short*)(buffer)), count);")

# vfetchoptimizer: local reference (unsigned int& remap = vertex_remap[index])
# -> pointer with explicit derefs.
vfo = simple_lower("vfetchoptimizer.cpp")
vfo = vfo.replace("unsigned int& remap = vertex_remap[index];",
                  "unsigned int* remap = &vertex_remap[index];")
vfo = vfo.replace("if (remap == ~0u)", "if (*remap == ~0u)")
vfo = vfo.replace("remap = next_vertex++;", "*remap = next_vertex++;")
vfo = vfo.replace("indices[i] = remap;", "indices[i] = *remap;")

OUT.write_text("#include <stdint.h>\n#include <stddef.h>\n#include <stdlib.h>\n" + hdr + "\n" + ig + "\n" + vc + "\n" + sm + "\n" + quant + "\n" + vcache_an + "\n" + vfetch_an + "\n" + spatial + "\n" + stripifier + "\n" + od_an + "\n" + od_opt + "\n" + ic + "\n" + vc_codec + "\n" + cl + "\n" + vf + "\n" + vfo)
print("written", OUT.stat().st_size)
