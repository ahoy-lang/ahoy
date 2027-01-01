package main

import (
	"sort"
	"strings"

	"ahoy"
)

// StdlibFunc represents a stdlib function definition
type StdlibFunc struct {
	Name       string
	Category   string
	MethodName string
	ReturnType string
	Params     string
	Doc        string
	Code       string
}

// ArrayMethods contains all array method implementations
var ArrayMethods = map[string]StdlibFunc{
	"length": {
		Name: "ahoy_array_length", Category: "array", MethodName: "length", ReturnType: "size_t",
		Params: "arr:array", Doc: "Returns the number of elements in the array",
		Code: "size_t ahoy_array_length(AhoyArray* arr) {\n    return arr->length;\n}\n",
	},
	"push": {
		Name: "ahoy_array_push", Category: "array", MethodName: "push", ReturnType: "array",
		Params: "arr:array, value:generic", Doc: "Adds an element to the end of the array",
		Code: "AhoyArray* ahoy_array_push(AhoyArray* arr, intptr_t value, AhoyValueType type) {\n    if (arr == NULL) return NULL;\n    AhoyArena* __aa = ahoy_arena_array_arena(arr);\n    if (arr->length >= arr->capacity) {\n        size_t __oldcap = arr->capacity;\n        if (arr->capacity > SIZE_MAX / 2) ahoy_alloc_fail(\"array too large\");\n        arr->capacity = arr->capacity == 0 ? 4 : arr->capacity * 2;\n        size_t __bytes = ahoy_checked_mul((size_t)arr->capacity, sizeof(intptr_t));\n        size_t __typeBytes = ahoy_checked_mul((size_t)arr->capacity, sizeof(AhoyValueType));\n        if (__aa) {\n            arr->data = ahoy_arena_realloc(__aa, arr->data, ahoy_checked_mul((size_t)__oldcap, sizeof(intptr_t)), __bytes);\n            arr->types = ahoy_arena_realloc(__aa, arr->types, ahoy_checked_mul((size_t)__oldcap, sizeof(AhoyValueType)), __typeBytes);\n        } else {\n            arr->data = ahoy_checked_realloc(arr->data, __bytes);\n            arr->types = ahoy_checked_realloc(arr->types, __typeBytes);\n        }\n    }\n    arr->data[arr->length] = value;\n    arr->types[arr->length] = type;\n    arr->length++;\n    return arr;\n}\n",
	},
	"pop": {
		Name: "ahoy_array_pop", Category: "array", MethodName: "pop", ReturnType: "intptr_t",
		Params: "arr:array", Doc: "Removes and returns the last element",
		Code: "intptr_t ahoy_array_pop(AhoyArray* arr) {\n    if (arr->length == 0) return 0;\n    return arr->data[--arr->length];\n}\n",
	},
	"total": {
		Name: "ahoy_array_total", Category: "array", MethodName: "total", ReturnType: "int",
		Params: "arr:array", Doc: "Returns the sum of all numeric elements",
		Code: "int ahoy_array_total(AhoyArray* arr) {\n    int total = 0;\n    for (size_t i = 0; i < arr->length; i++) {\n        total += (int)arr->data[i];\n    }\n    return total;\n}\n",
	},
	"has": {
		Name: "ahoy_array_has", Category: "array", MethodName: "has", ReturnType: "bool",
		Params: "arr:array, value:generic", Doc: "Checks if the array contains a specific element (strings compare by content)",
		Code: "int ahoy_array_has(AhoyArray* arr, intptr_t value, AhoyValueType vtype) {\n    int i;\n    if (arr == NULL) return 0;\n    for (i = 0; i < arr->length; i++) {\n        if (vtype == AHOY_TYPE_STRING && arr->types != NULL && arr->types[i] == AHOY_TYPE_STRING) {\n            const char* a = (const char*)(intptr_t)arr->data[i];\n            const char* b = (const char*)(intptr_t)value;\n            if (a != NULL && b != NULL && strcmp(a, b) == 0) return 1;\n            if (a == NULL && b == NULL) return 1;\n        } else if (vtype == AHOY_TYPE_FLOAT && arr->types != NULL && arr->types[i] == AHOY_TYPE_FLOAT) {\n            if (arr->data[i] && value && *(double*)(intptr_t)arr->data[i] == *(double*)(intptr_t)value) return 1;\n        } else if (arr->data[i] == value) return 1;\n    }\n    return 0;\n}\n",
	},
	"sort": {
		Name: "ahoy_array_sort", Category: "array", MethodName: "sort", ReturnType: "array",
		Params: "arr:array", Doc: "Sorts the array in ascending order",
		Code: "int __ahoy_compare_int(const void* a, const void* b) {\n    intptr_t x = *(intptr_t*)a, y = *(intptr_t*)b;\n    return (x > y) - (x < y);\n}\nint __ahoy_compare_float_slot(const void* a, const void* b) {\n    double x = **(double**)a, y = **(double**)b;\n    return (x > y) - (x < y);\n}\nint __ahoy_compare_string_slot(const void* a, const void* b) {\n    const char* x = *(const char**)a; const char* y = *(const char**)b;\n    return strcmp(x ? x : \"\", y ? y : \"\");\n}\nAhoyArray* ahoy_array_sort(AhoyArray* arr) {\n    if (arr != NULL && arr->length > 1 && arr->types != NULL) {\n        if (arr->types[0] == AHOY_TYPE_FLOAT) qsort(arr->data, arr->length, sizeof(intptr_t), __ahoy_compare_float_slot);\n        else if (arr->types[0] == AHOY_TYPE_STRING) qsort(arr->data, arr->length, sizeof(intptr_t), __ahoy_compare_string_slot);\n        else qsort(arr->data, arr->length, sizeof(intptr_t), __ahoy_compare_int);\n    }\n    return arr;\n}\n",
	},
	"sort_strings": {
		Name: "ahoy_array_sort_strings", Category: "array", MethodName: "sort_strings", ReturnType: "array",
		Params: "arr:array[string]", Doc: "Sorts a string array with strcmp (for fs_list-style listings)",
		Code: "int __ahoy_compare_str(const void* a, const void* b) {\n    const char* sa = *(char* const*)a;\n    const char* sb = *(char* const*)b;\n    if (!sa) sa = \"\";\n    if (!sb) sb = \"\";\n    return strcmp(sa, sb);\n}\n\nAhoyArray* ahoy_array_sort_strings(AhoyArray* arr) {\n    qsort(arr->data, arr->length, sizeof(intptr_t), __ahoy_compare_str);\n    return arr;\n}\n",
	},
	"reverse": {
		Name: "ahoy_array_reverse", Category: "array", MethodName: "reverse", ReturnType: "array",
		Params: "arr:array", Doc: "Reverses the array in place",
		Code: "AhoyArray* ahoy_array_reverse(AhoyArray* arr) {\n    for (size_t i = 0; i < arr->length / 2; i++) {\n        intptr_t temp = arr->data[i];\n        arr->data[i] = arr->data[arr->length - 1 - i];\n        arr->data[arr->length - 1 - i] = temp;\n    }\n    return arr;\n}\n",
	},
	"shuffle": {
		Name: "ahoy_array_shuffle", Category: "array", MethodName: "shuffle", ReturnType: "array",
		Params: "arr:array", Doc: "Randomly shuffles the array",
		Code: "AhoyArray* ahoy_array_shuffle(AhoyArray* arr) {\n    if (arr == NULL || arr->length < 2) return arr;\n    for (size_t i = arr->length - 1; i > 0; i--) {\n        size_t j = (size_t)ahoy_rand() % (i + 1);\n        intptr_t temp = arr->data[i];\n        arr->data[i] = arr->data[j];\n        arr->data[j] = temp;\n    }\n    return arr;\n}\n",
	},
	"pick": {
		Name: "ahoy_array_pick", Category: "array", MethodName: "pick", ReturnType: "intptr_t",
		Params: "arr:array", Doc: "Returns a random element from the array",
		Code: "intptr_t ahoy_array_pick(AhoyArray* arr) {\n    if (arr->length == 0) return 0;\n    return arr->data[ahoy_rand() % arr->length];\n}\n",
	},
	"fill": {
		Name: "ahoy_array_fill", Category: "array", MethodName: "fill", ReturnType: "array",
		Params: "arr:array, value:generic, count:int", Doc: "Fills the array with the specified value",
		Code: "AhoyArray* ahoy_array_fill(AhoyArray* arr, intptr_t value, AhoyValueType type, int free_old_strings, int count) {\n    if (count <= 0) return arr;\n    if (arr->capacity < count) {\n        size_t __oldcap = arr->capacity;\n        arr->capacity = count;\n        size_t __bytes = ahoy_checked_mul((size_t)count, sizeof(intptr_t));\n        size_t __typeBytes = ahoy_checked_mul((size_t)count, sizeof(AhoyValueType));\n        AhoyArena* __aa = ahoy_arena_array_arena(arr);\n        if (__aa) {\n            arr->data = ahoy_arena_realloc(__aa, arr->data, ahoy_checked_mul((size_t)__oldcap, sizeof(intptr_t)), __bytes);\n            arr->types = ahoy_arena_realloc(__aa, arr->types, ahoy_checked_mul((size_t)__oldcap, sizeof(AhoyValueType)), __typeBytes);\n        } else {\n            arr->data = ahoy_checked_realloc(arr->data, __bytes);\n            arr->types = ahoy_checked_realloc(arr->types, __typeBytes);\n        }\n    }\n    size_t __oldlen = arr->length;\n    for (size_t i = 0; i < __oldlen; i++) {\n        if (arr->types && arr->types[i] == AHOY_TYPE_FLOAT && arr->data[i]) free((void*)arr->data[i]);\n    }\n    for (size_t i = 0; i < __oldlen; i++) {\n        if (free_old_strings && arr->types && arr->types[i] == AHOY_TYPE_STRING && arr->data[i]) free((void*)arr->data[i]);\n    }\n    for (size_t i = 0; i < count; i++) {\n        arr->data[i] = (type == AHOY_TYPE_FLOAT || type == AHOY_TYPE_STRING) ? (intptr_t)ahoy_dict_copy_value((void*)value, type) : value;\n        arr->types[i] = type;\n    }\n    if (type == AHOY_TYPE_FLOAT && value) free((void*)value);\n    arr->length = count;\n    return arr;\n}\n",
	},
	"remove": {
		Name: "ahoy_array_remove", Category: "array", MethodName: "remove", ReturnType: "array",
		Params: "arr:array, index:int", Doc: "Removes the element at the specified index",
		Code: "AhoyArray* ahoy_array_remove(AhoyArray* arr, int index) {\n    if (arr == NULL || index < 0 || index >= arr->length) return arr;\n    for (size_t i = index; i < arr->length - 1; i++) {\n        arr->data[i] = arr->data[i + 1];\n        arr->types[i] = arr->types[i + 1];\n    }\n    arr->length--;\n    return arr;\n}\n",
	},
}

// DictMethods contains all dictionary method implementations
var DictMethods = map[string]StdlibFunc{
	"size": {
		Name: "ahoy_dict_size", Category: "dict", MethodName: "size", ReturnType: "int",
		Params: "d:dict", Doc: "Returns the number of key-value pairs",
		Code: "int ahoy_dict_size(HashMap* dict) {\n    if (dict == NULL) return 0;\n    return dict->size;\n}\n",
	},
	"clear": {
		Name: "ahoy_dict_clear", Category: "dict", MethodName: "clear", ReturnType: "void",
		Params: "d:dict", Doc: "Removes all entries from the dictionary",
		Code: "void ahoy_dict_clear(HashMap* dict) {\n    if (dict == NULL) return;\n    for (size_t i = 0; i < dict->capacity; i++) {\n        HashMapEntry* entry = dict->buckets[i];\n        while (entry != NULL) {\n            HashMapEntry* temp = entry;\n            entry = entry->next;\n            free(temp->key);\n            if (temp->value != NULL && (temp->valueType == AHOY_TYPE_STRING || temp->valueType == AHOY_TYPE_FLOAT))\n                free(temp->value);\n            free(temp);\n        }\n        dict->buckets[i] = NULL;\n    }\n    dict->size = 0;\n}\n",
	},
	"has": {
		Name: "ahoy_dict_has", Category: "dict", MethodName: "has", ReturnType: "bool",
		Params: "d:dict, key:string", Doc: "Checks if a key exists (including keys whose value is 0 or null)",
		Code: "int ahoy_dict_has(HashMap* dict, char* key) {\n    return ahoy_dict_has_key(dict, key);\n}\n",
	},
	"has_all": {
		Name: "ahoy_dict_has_all", Category: "dict", MethodName: "has_all", ReturnType: "bool",
		Params: "d:dict, keys:array[string]", Doc: "Checks if all keys exist",
		Code: "int ahoy_dict_has_all(HashMap* dict, AhoyArray* keys) {\n    if (dict == NULL || keys == NULL) return 0;\n    for (size_t i = 0; i < keys->length; i++) {\n        char* key = (char*)(intptr_t)keys->data[i];\n        if (!ahoy_dict_has_key(dict, key)) return 0;\n    }\n    return 1;\n}\n",
	},
	"get": {
		Name: "ahoy_dict_get", Category: "dict", MethodName: "get", ReturnType: "generic",
		Params: "d:dict, key:string, default:generic", Doc: "Returns the value for key, or default when the key is absent",
		// The typed call is emitted inline by generateDictGet; the runtime
		// helpers are declared with the hash map.
		Code: "",
	},
	"remove": {
		Name: "ahoy_dict_remove", Category: "dict", MethodName: "remove", ReturnType: "bool",
		Params: "d:dict, key:string", Doc: "Removes key and returns true when it was present",
		Code: "int ahoy_dict_remove(HashMap* dict, char* key) {\n    return ahoy_dict_remove_key(dict, key);\n}\n",
	},
	"delete": {
		Name: "ahoy_dict_delete", Category: "dict", MethodName: "delete", ReturnType: "bool",
		Params: "d:dict, key:string", Doc: "Alias for remove(key)",
		Code: "int ahoy_dict_delete(HashMap* dict, char* key) {\n    return ahoy_dict_remove_key(dict, key);\n}\n",
	},
	"keys": {
		Name: "ahoy_dict_keys", Category: "dict", MethodName: "keys", ReturnType: "array[string]",
		Params: "d:dict", Doc: "Returns all keys as fresh strings",
		Code: `AhoyArray* ahoy_dict_keys(HashMap* dict) {
    AhoyArray* out = ahoy_array_new_shell(NULL, 1, AHOY_TYPE_STRING, 0, 0);
    if (dict == NULL || dict->size == 0) return out;
    for (size_t i = 0; i < dict->capacity; i++) {
        HashMapEntry* entry = dict->buckets[i];
        while (entry != NULL) {
            if (out->length == out->capacity) {
                out->capacity = out->capacity == 0 ? 4 : out->capacity * 2;
                out->data = (intptr_t*)ahoy_checked_realloc(out->data, ahoy_checked_mul((size_t)out->capacity, sizeof(intptr_t)));
                out->types = (AhoyValueType*)ahoy_checked_realloc(out->types, ahoy_checked_mul((size_t)out->capacity, sizeof(AhoyValueType)));
            }
            out->data[out->length] = (intptr_t)strdup(entry->key);
            out->types[out->length] = AHOY_TYPE_STRING;
            out->length++;
            entry = entry->next;
        }
    }
    return out;
}
`,
	},
	"values": {
		Name: "ahoy_dict_values", Category: "dict", MethodName: "values", ReturnType: "array",
		Params: "d:dict", Doc: "Returns all values, preserving their runtime types",
		Code: `AhoyArray* ahoy_dict_values(HashMap* dict) {
    AhoyArray* out = ahoy_array_new_shell(NULL, 0, AHOY_TYPE_INT, 0, 0);
    if (dict == NULL || dict->size == 0) return out;
    for (size_t i = 0; i < dict->capacity; i++) {
        HashMapEntry* entry = dict->buckets[i];
        while (entry != NULL) {
            if (out->length == out->capacity) {
                out->capacity = out->capacity == 0 ? 4 : out->capacity * 2;
                out->data = (intptr_t*)ahoy_checked_realloc(out->data, ahoy_checked_mul((size_t)out->capacity, sizeof(intptr_t)));
                out->types = (AhoyValueType*)ahoy_checked_realloc(out->types, ahoy_checked_mul((size_t)out->capacity, sizeof(AhoyValueType)));
            }
            out->data[out->length] = (intptr_t)ahoy_dict_copy_value(entry->value, entry->valueType);
            out->types[out->length] = entry->valueType;
            out->length++;
            entry = entry->next;
        }
    }
    return out;
}
`,
	},
	"sort_keys": {
		Name: "ahoy_dict_sort_keys", Category: "dict", MethodName: "sort_keys", ReturnType: "array[string]",
		Params: "d:dict", Doc: "Returns the dictionary's keys sorted alphabetically",
		Code: `int __ahoy_compare_keys(const void* a, const void* b) {
    return strcmp(*(char* const*)a, *(char* const*)b);
}

AhoyArray* ahoy_dict_sort_keys(HashMap* dict) {
    AhoyArray* out = ahoy_array_new_shell(NULL, 1, AHOY_TYPE_STRING, 0, 0);
    if (dict == NULL || dict->size == 0) return out;
    char** keys = (char**)ahoy_checked_malloc(ahoy_checked_mul((size_t)dict->size, sizeof(char*)));
    size_t idx = 0;
    for (size_t i = 0; i < dict->capacity; i++) {
        HashMapEntry* entry = dict->buckets[i];
        while (entry != NULL) {
            keys[idx++] = entry->key;
            entry = entry->next;
        }
    }
    qsort(keys, dict->size, sizeof(char*), __ahoy_compare_keys);
    for (size_t i = 0; i < dict->size; i++) {
        char* copy = (char*)ahoy_checked_malloc(strlen(keys[i]) + 1);
        strcpy(copy, keys[i]);
        if (out->length == out->capacity) {
            out->capacity = out->capacity == 0 ? 4 : out->capacity * 2;
            out->data = (intptr_t*)ahoy_checked_realloc(out->data, ahoy_checked_mul((size_t)out->capacity, sizeof(intptr_t)));
            out->types = (AhoyValueType*)ahoy_checked_realloc(out->types, ahoy_checked_mul((size_t)out->capacity, sizeof(AhoyValueType)));
        }
        out->data[out->length] = (intptr_t)copy;
        out->types[out->length] = AHOY_TYPE_STRING;
        out->length++;
    }
    free(keys);
    return out;
}
`,
	},
	"sort_values": {
		Name: "ahoy_dict_sort_values", Category: "dict", MethodName: "sort_values", ReturnType: "array",
		Params: "d:dict", Doc: "Returns the dictionary's values sorted ascending",
		Code: `AhoyArray* ahoy_dict_sort_values(HashMap* dict) {
    AhoyArray* out = ahoy_array_new_shell(NULL, 0, AHOY_TYPE_INT, 0, 0);
    if (dict == NULL || dict->size == 0) return out;
    AhoyDictSortRow* rows = (AhoyDictSortRow*)ahoy_checked_malloc(
        ahoy_checked_mul((size_t)dict->size, sizeof(AhoyDictSortRow)));
    size_t idx = 0;
    for (size_t i = 0; i < dict->capacity; i++) {
        HashMapEntry* entry = dict->buckets[i];
        while (entry != NULL) {
            rows[idx].key = entry->key;
            rows[idx].value = entry->value;
            rows[idx].type = entry->valueType;
            idx++;
            entry = entry->next;
        }
    }
    qsort(rows, dict->size, sizeof(AhoyDictSortRow), ahoy_dict_cmp_value);
    for (size_t i = 0; i < dict->size; i++) {
        if (out->length == out->capacity) {
            out->capacity = out->capacity == 0 ? 4 : out->capacity * 2;
            out->data = (intptr_t*)ahoy_checked_realloc(out->data, ahoy_checked_mul((size_t)out->capacity, sizeof(intptr_t)));
            out->types = (AhoyValueType*)ahoy_checked_realloc(out->types, ahoy_checked_mul((size_t)out->capacity, sizeof(AhoyValueType)));
        }
        out->data[out->length] = (intptr_t)ahoy_dict_copy_value(rows[i].value, rows[i].type);
        out->types[out->length] = rows[i].type;
        out->length++;
    }
    free(rows);
    return out;
}
`,
	},
	"sort_keys_by_value": {
		Name: "ahoy_dict_sort_keys_by_value", Category: "dict", MethodName: "sort_keys_by_value", ReturnType: "array[string]",
		Params: "d:dict", Doc: "Returns the dictionary's keys ordered by their values (ascending)",
		Code: `AhoyArray* ahoy_dict_sort_keys_by_value(HashMap* dict) {
    AhoyArray* out = ahoy_array_new_shell(NULL, 1, AHOY_TYPE_STRING, 0, 0);
    if (dict == NULL || dict->size == 0) return out;
    AhoyDictSortRow* rows = (AhoyDictSortRow*)ahoy_checked_malloc(
        ahoy_checked_mul((size_t)dict->size, sizeof(AhoyDictSortRow)));
    size_t idx = 0;
    for (size_t i = 0; i < dict->capacity; i++) {
        HashMapEntry* entry = dict->buckets[i];
        while (entry != NULL) {
            rows[idx].key = entry->key;
            rows[idx].value = entry->value;
            rows[idx].type = entry->valueType;
            idx++;
            entry = entry->next;
        }
    }
    qsort(rows, dict->size, sizeof(AhoyDictSortRow), ahoy_dict_cmp_value);
    for (size_t i = 0; i < dict->size; i++) {
        char* copy = (char*)ahoy_checked_malloc(strlen(rows[i].key) + 1);
        strcpy(copy, rows[i].key);
        if (out->length == out->capacity) {
            out->capacity = out->capacity == 0 ? 4 : out->capacity * 2;
            out->data = (intptr_t*)ahoy_checked_realloc(out->data, ahoy_checked_mul((size_t)out->capacity, sizeof(intptr_t)));
            out->types = (AhoyValueType*)ahoy_checked_realloc(out->types, ahoy_checked_mul((size_t)out->capacity, sizeof(AhoyValueType)));
        }
        out->data[out->length] = (intptr_t)copy;
        out->types[out->length] = AHOY_TYPE_STRING;
        out->length++;
    }
    free(rows);
    return out;
}
`,
	},
	"sort": {
		Name: "ahoy_dict_sort", Category: "dict", MethodName: "sort", ReturnType: "array[string]",
		Params: "d:dict", Doc: "Deprecated alias for sort_keys()",
		Code: "AhoyArray* ahoy_dict_sort(HashMap* dict) {\n    return ahoy_dict_sort_keys(dict);\n}\n",
	},
	"stable_sort": {
		Name: "ahoy_dict_stable_sort", Category: "dict", MethodName: "stable_sort", ReturnType: "array[string]",
		Params: "d:dict", Doc: "Deprecated alias for sort_keys()",
		Code: "AhoyArray* ahoy_dict_stable_sort(HashMap* dict) {\n    return ahoy_dict_sort_keys(dict);\n}\n",
	},
	"merge": {
		Name: "ahoy_dict_merge", Category: "dict", MethodName: "merge", ReturnType: "dict",
		Params: "d:dict, other:dict", Doc: "Merges two dictionaries",
		Code: `HashMap* ahoy_dict_merge(HashMap* dict1, HashMap* dict2) {
    if (dict1 == NULL) return dict2;
    if (dict2 == NULL) return dict1;
    HashMap* merged = createHashMap(dict1->capacity + dict2->capacity);
    for (size_t n = 0; n < 2; n++) {
        HashMap* src = n == 0 ? dict1 : dict2;
        for (size_t i = 0; i < src->capacity; i++) {
            HashMapEntry* entry = src->buckets[i];
            while (entry != NULL) {
                void* value = ahoy_dict_copy_value(entry->value, entry->valueType);
                hashMapPutTyped(merged, entry->key, value, entry->valueType);
                entry = entry->next;
            }
        }
    }
    return merged;
}
`,
	},
}

// StringMethods contains all string method implementations
var StringMethods = map[string]StdlibFunc{
	"dup": {
		Name: "ahoy_string_dup", Category: "string", MethodName: "dup", ReturnType: "string",
		Params: "s:string", Doc: "Duplicates a string (use dupe)",
		Code: "char* ahoy_string_dup(const char* src) {\n    if (!src) return NULL;\n    char* dest = ahoy_checked_malloc(ahoy_checked_add(strlen(src), 1));\n    strcpy(dest, src);\n    return dest;\n}\n",
	},
	"dupe": {
		Name: "ahoy_string_dupe", Category: "string", MethodName: "dupe", ReturnType: "string",
		Params: "s:string", Doc: "Duplicates a string (canonical spelling; dup was removed)",
		Code: "char* ahoy_string_dupe(const char* src) {\n    if (!src) return NULL;\n    char* dest = ahoy_checked_malloc(ahoy_checked_add(strlen(src), 1));\n    strcpy(dest, src);\n    return dest;\n}\n",
	},
	"length": {
		Name: "ahoy_string_length", Category: "string", MethodName: "length", ReturnType: "int",
		Params: "s:string", Doc: "Returns string length",
		Code: "int ahoy_string_length(const char* str) {\n    return str ? strlen(str) : 0;\n}\n",
	},
	"upper": {
		Name: "ahoy_string_upper", Category: "string", MethodName: "upper", ReturnType: "string",
		Params: "s:string", Doc: "Converts to uppercase",
		Code: "char* ahoy_string_upper(const char* str) {\n    if (!str) return NULL;\n    char* result = ahoy_string_dup(str);\n    for (int i = 0; result[i]; i++) {\n        result[i] = toupper(result[i]);\n    }\n    return result;\n}\n",
	},
	"lower": {
		Name: "ahoy_string_lower", Category: "string", MethodName: "lower", ReturnType: "string",
		Params: "s:string", Doc: "Converts to lowercase",
		Code: "char* ahoy_string_lower(const char* str) {\n    if (!str) return NULL;\n    char* result = ahoy_string_dup(str);\n    for (int i = 0; result[i]; i++) {\n        result[i] = tolower(result[i]);\n    }\n    return result;\n}\n",
	},
	"replace": {
		Name: "ahoy_string_replace", Category: "string", MethodName: "replace", ReturnType: "string",
		Params: "s:string, old:string, new:string", Doc: "Replaces occurrences",
		Code: "char* ahoy_string_replace(const char* str, const char* old, const char* new_str) {\n    if (!str || !old || !new_str || !old[0]) return ahoy_string_dup(str);\n    int count = 0;\n    const char* tmp = str;\n    while ((tmp = strstr(tmp, old))) {\n        count++;\n        tmp += strlen(old);\n    }\n    int old_len = strlen(old);\n    int new_len = strlen(new_str);\n    int result_len = strlen(str) + count * (new_len - old_len);\n    char* result = ahoy_checked_malloc(ahoy_checked_add((size_t)result_len, 1));\n    char* ptr = result;\n    while (*str) {\n        if (strstr(str, old) == str) {\n            strcpy(ptr, new_str);\n            ptr += new_len;\n            str += old_len;\n        } else {\n            *ptr++ = *str++;\n        }\n    }\n    *ptr = '\\0';\n    return result;\n}\n",
	},
	"contains": {
		Name: "ahoy_string_contains", Category: "string", MethodName: "contains", ReturnType: "bool",
		Params: "s:string, substr:string", Doc: "Checks for substring",
		Code: "bool ahoy_string_contains(const char* str, const char* substr) {\n    if (!str || !substr) return false;\n    return strstr(str, substr) != NULL;\n}\n",
	},
	"strip": {
		Name: "ahoy_string_strip", Category: "string", MethodName: "strip", ReturnType: "string",
		Params: "s:string", Doc: "Removes whitespace",
		Code: "char* ahoy_string_strip(const char* str) {\n    if (!str) return NULL;\n    while (*str && isspace(*str)) str++;\n    if (!*str) return ahoy_string_dup(\"\");\n    const char* end = str + strlen(str) - 1;\n    while (end > str && isspace(*end)) end--;\n    int len = end - str + 1;\n    char* result = ahoy_checked_malloc(ahoy_checked_add((size_t)len, 1));\n    strncpy(result, str, len);\n    result[len] = '\\0';\n    return result;\n}\n",
	},
	"count": {
		Name: "ahoy_string_count", Category: "string", MethodName: "count", ReturnType: "int",
		Params: "s:string, substr:string", Doc: "Counts occurrences",
		Code: "int ahoy_string_count(const char* str, const char* substr) {\n    if (!str || !substr || !substr[0]) return 0;\n    int count = 0;\n    const char* tmp = str;\n    while ((tmp = strstr(tmp, substr))) {\n        count++;\n        tmp += strlen(substr);\n    }\n    return count;\n}\n",
	},
	"lpad": {
		Name: "ahoy_string_lpad", Category: "string", MethodName: "lpad", ReturnType: "string",
		Params: "s:string, length:int, pad:string", Doc: "Left-pads string",
		Code: "char* ahoy_string_lpad(const char* str, int length, const char* pad) {\n    if (!str || !pad || !pad[0]) return ahoy_string_dup(str);\n    int str_len = strlen(str);\n    if (str_len >= length) return ahoy_string_dup(str);\n    int pad_len = length - str_len;\n    char* result = ahoy_checked_malloc(ahoy_checked_add((size_t)length, 1));\n    int pad_char_len = strlen(pad);\n    for (int i = 0; i < pad_len; i++) {\n        result[i] = pad[i % pad_char_len];\n    }\n    strcpy(result + pad_len, str);\n    return result;\n}\n",
	},
	"rpad": {
		Name: "ahoy_string_rpad", Category: "string", MethodName: "rpad", ReturnType: "string",
		Params: "s:string, length:int, pad:string", Doc: "Right-pads string",
		Code: "char* ahoy_string_rpad(const char* str, int length, const char* pad) {\n    if (!str || !pad || !pad[0]) return ahoy_string_dup(str);\n    int str_len = strlen(str);\n    if (str_len >= length) return ahoy_string_dup(str);\n    int pad_len = length - str_len;\n    char* result = ahoy_checked_malloc(ahoy_checked_add((size_t)length, 1));\n    strcpy(result, str);\n    int pad_char_len = strlen(pad);\n    for (int i = 0; i < pad_len; i++) {\n        result[str_len + i] = pad[i % pad_char_len];\n    }\n    result[length] = '\\0';\n    return result;\n}\n",
	},
	"pad": {
		Name: "ahoy_string_pad", Category: "string", MethodName: "pad", ReturnType: "string",
		Params: "s:string, length:int, pad:string", Doc: "Center-pads string",
		Code: "char* ahoy_string_pad(const char* str, int length, const char* pad) {\n    if (!str || !pad || !pad[0]) return ahoy_string_dup(str);\n    int str_len = strlen(str);\n    if (str_len >= length) return ahoy_string_dup(str);\n    int total_pad = length - str_len;\n    int left_pad = total_pad / 2;\n    int right_pad = total_pad - left_pad;\n    char* result = ahoy_checked_malloc(ahoy_checked_add((size_t)length, 1));\n    int pad_char_len = strlen(pad);\n    for (int i = 0; i < left_pad; i++) {\n        result[i] = pad[i % pad_char_len];\n    }\n    strcpy(result + left_pad, str);\n    for (int i = 0; i < right_pad; i++) {\n        result[left_pad + str_len + i] = pad[i % pad_char_len];\n    }\n    result[length] = '\\0';\n    return result;\n}\n",
	},
	"match": {
		Name: "ahoy_string_match", Category: "string", MethodName: "match", ReturnType: "bool",
		Params: "s:string, pattern:string", Doc: "Regex match",
		Code: "bool ahoy_string_match(const char* str, const char* pattern) {\n    if (!str || !pattern) return false;\n    regex_t regex;\n    int ret = regcomp(&regex, pattern, REG_EXTENDED | REG_NOSUB);\n    if (ret) return false;\n    ret = regexec(&regex, str, 0, NULL, 0);\n    regfree(&regex);\n    return ret == 0;\n}\n",
	},
	"get_file": {
		Name: "ahoy_string_get_file", Category: "string", MethodName: "get_file", ReturnType: "string",
		Params: "path:string", Doc: "Gets filename from path",
		Code: "char* ahoy_string_get_file(const char* path) {\n    if (!path) return NULL;\n    const char* filename = strrchr(path, '/');\n    if (!filename) filename = strrchr(path, '\\\\');\n    if (!filename) return ahoy_string_dup(path);\n    return ahoy_string_dup(filename + 1);\n}\n",
	},
	"camel_case": {
		Name: "ahoy_string_camel_case", Category: "string", MethodName: "camel_case", ReturnType: "string",
		Params: "s:string", Doc: "Converts to camelCase",
		Code: "char* ahoy_string_camel_case(const char* str) {\n    if (!str) return NULL;\n    char* result = ahoy_checked_malloc(ahoy_checked_add(strlen(str), 1));\n    int j = 0;\n    bool capitalize_next = false;\n    bool first = true;\n    for (int i = 0; str[i]; i++) {\n        if (str[i] == ' ' || str[i] == '_' || str[i] == '-') {\n            capitalize_next = true;\n        } else if (capitalize_next) {\n            result[j++] = toupper(str[i]);\n            capitalize_next = false;\n        } else if (first) {\n            result[j++] = tolower(str[i]);\n            first = false;\n        } else {\n            result[j++] = str[i];\n        }\n    }\n    result[j] = '\\0';\n    return result;\n}\n",
	},
	"snake_case": {
		Name: "ahoy_string_snake_case", Category: "string", MethodName: "snake_case", ReturnType: "string",
		Params: "s:string", Doc: "Converts to snake_case",
		Code: "char* ahoy_string_snake_case(const char* str) {\n    if (!str) return NULL;\n    char* result = ahoy_checked_malloc(ahoy_checked_add(ahoy_checked_mul(strlen(str), 2), 1));\n    int j = 0;\n    for (int i = 0; str[i]; i++) {\n        if (str[i] == ' ' || str[i] == '-') {\n            result[j++] = '_';\n        } else if (isupper(str[i]) && i > 0) {\n            result[j++] = '_';\n            result[j++] = tolower(str[i]);\n        } else {\n            result[j++] = tolower(str[i]);\n        }\n    }\n    result[j] = '\\0';\n    return result;\n}\n",
	},
	"pascal_case": {
		Name: "ahoy_string_pascal_case", Category: "string", MethodName: "pascal_case", ReturnType: "string",
		Params: "s:string", Doc: "Converts to PascalCase",
		Code: "char* ahoy_string_pascal_case(const char* str) {\n    if (!str) return NULL;\n    char* result = ahoy_checked_malloc(ahoy_checked_add(strlen(str), 1));\n    int j = 0;\n    bool capitalize_next = true;\n    for (int i = 0; str[i]; i++) {\n        if (str[i] == ' ' || str[i] == '_' || str[i] == '-') {\n            capitalize_next = true;\n        } else if (capitalize_next) {\n            result[j++] = toupper(str[i]);\n            capitalize_next = false;\n        } else {\n            result[j++] = tolower(str[i]);\n        }\n    }\n    result[j] = '\\0';\n    return result;\n}\n",
	},
	"kebab_case": {
		Name: "ahoy_string_kebab_case", Category: "string", MethodName: "kebab_case", ReturnType: "string",
		Params: "s:string", Doc: "Converts to kebab-case",
		Code: "char* ahoy_string_kebab_case(const char* str) {\n    if (!str) return NULL;\n    char* result = ahoy_checked_malloc(ahoy_checked_add(ahoy_checked_mul(strlen(str), 2), 1));\n    int j = 0;\n    for (int i = 0; str[i]; i++) {\n        if (str[i] == ' ' || str[i] == '_') {\n            result[j++] = '-';\n        } else if (isupper(str[i]) && i > 0) {\n            result[j++] = '-';\n            result[j++] = tolower(str[i]);\n        } else {\n            result[j++] = tolower(str[i]);\n        }\n    }\n    result[j] = '\\0';\n    return result;\n}\n",
	},
	"split": {
		Name: "ahoy_string_split", Category: "string", MethodName: "split", ReturnType: "array[string]",
		Params: "s:string, delimiter:string", Doc: "Splits string by delimiter",
		Code: "char** ahoy_string_split(const char* str, const char* delim) {\n    if (!str || !delim) return NULL;\n    char* str_copy = ahoy_string_dup(str);\n    int count = 1;\n    for (const char* p = str; *p; p++) {\n        if (strstr(p, delim) == p) count++;\n    }\n    char** result = ahoy_checked_malloc(ahoy_checked_mul((size_t)(count + 1), sizeof(char*)));\n    char* token = strtok(str_copy, delim);\n    int i = 0;\n    while (token != NULL) {\n        result[i++] = ahoy_string_dup(token);\n        token = strtok(NULL, delim);\n    }\n    result[i] = NULL;\n    free(str_copy);\n    return result;\n}\n",
	},
	"contains_ci": {
		Name: "ahoy_string_contains_ci", Category: "string", MethodName: "contains_ci", ReturnType: "bool",
		Params: "s:string, substr:string", Doc: "Case-insensitive substring check",
		Code: "bool ahoy_string_contains_ci(const char* str, const char* substr) {\n    size_t i, j;\n    size_t n, m;\n    if (!str || !substr || !substr[0]) return false;\n    n = strlen(str); m = strlen(substr);\n    if (m > n) return false;\n    for (i = 0; i + m <= n; i++) {\n        for (j = 0; j < m; j++) {\n            if (tolower((unsigned char)str[i + j]) != tolower((unsigned char)substr[j])) break;\n        }\n        if (j == m) return true;\n    }\n    return false;\n}\n",
	},
	"byte_at": {
		Name: "ahoy_string_byte_at", Category: "string", MethodName: "byte_at", ReturnType: "int",
		Params: "s:string, i:int", Doc: "Byte at index i (0-255), -1 when out of range",
		Code: "int ahoy_string_byte_at(const char* text, int i) {\n    const char* base = text ? text : \"\";\n    size_t n = strlen(base);\n    if (i < 0 || (size_t)i >= n) return -1;\n    return (unsigned char)base[i];\n}\n",
	},
	"byte_len": {
		Name: "ahoy_string_byte_len", Category: "string", MethodName: "byte_len", ReturnType: "int",
		Params: "s:string", Doc: "Byte length (same as length; explicit for UTF-8 code)",
		Code: "int ahoy_string_byte_len(const char* text) {\n    return (int)strlen(text ? text : \"\");\n}\n",
	},
	"byte_slice": {
		Name: "ahoy_string_byte_slice", Category: "string", MethodName: "byte_slice", ReturnType: "string",
		Params: "s:string, a:int, b:int", Doc: "UTF-8-safe slice: positions snap down to lead bytes",
		Code: "char* ahoy_string_byte_slice(const char* text, int a, int b) {\n    const char* base = text ? text : \"\";\n    size_t len = strlen(base);\n    size_t s0 = ahoy_string_snap(base, len, a < 0 ? 0 : (size_t)a);\n    size_t s1 = ahoy_string_snap(base, len, b < 0 ? 0 : (size_t)b);\n    if (s1 < s0) s1 = s0;\n    char* out = ahoy_checked_malloc(ahoy_checked_add(s1 - s0, 1));\n    memcpy(out, base + s0, s1 - s0);\n    out[s1 - s0] = 0;\n    return out;\n}\n",
	},
	"prefix": {
		Name: "ahoy_string_prefix", Category: "string", MethodName: "prefix", ReturnType: "string",
		Params: "s:string, n:int", Doc: "First n bytes snapped down to a UTF-8 boundary",
		Code: "char* ahoy_string_prefix(const char* text, int n) {\n    const char* base = text ? text : \"\";\n    size_t len = strlen(base);\n    size_t k = ahoy_string_snap(base, len, n < 0 ? 0 : (size_t)n);\n    char* out = ahoy_checked_malloc(ahoy_checked_add(k, 1));\n    memcpy(out, base, k);\n    out[k] = 0;\n    return out;\n}\n",
	},
	"insert_at": {
		Name: "ahoy_string_insert_at", Category: "string", MethodName: "insert_at", ReturnType: "string",
		Params: "s:string, pos:int, code:int", Doc: "Insert codepoint at byte pos (snapped); encodes as UTF-8",
		Code: "char* ahoy_string_insert_at(const char* text, int pos, int ch) {\n    const char* base = text ? text : \"\";\n    size_t len = strlen(base);\n    size_t at = ahoy_string_snap(base, len, pos < 0 ? 0 : (size_t)pos);\n    char enc[4]; int nb = 1;\n    if (ch < 0) ch = 0;\n    if (ch < 0x80) { enc[0] = (char)ch; nb = 1; }\n    else if (ch < 0x800) { enc[0] = (char)(0xC0 | (ch >> 6)); enc[1] = (char)(0x80 | (ch & 0x3F)); nb = 2; }\n    else if (ch < 0x10000) { enc[0] = (char)(0xE0 | (ch >> 12)); enc[1] = (char)(0x80 | ((ch >> 6) & 0x3F)); enc[2] = (char)(0x80 | (ch & 0x3F)); nb = 3; }\n    else { enc[0] = '?'; nb = 1; }\n    char* out = ahoy_checked_malloc(ahoy_checked_add(ahoy_checked_add(len, (size_t)nb), 1));\n    memcpy(out, base, at);\n    memcpy(out + at, enc, (size_t)nb);\n    memcpy(out + at + (size_t)nb, base + at, len - at + 1);\n    return out;\n}\n",
	},
	"delete_range": {
		Name: "ahoy_string_delete_range", Category: "string", MethodName: "delete_range", ReturnType: "string",
		Params: "s:string, a:int, b:int", Doc: "Delete byte range [a,b) snapped to UTF-8 boundaries",
		Code: "char* ahoy_string_delete_range(const char* text, int a, int b) {\n    const char* base = text ? text : \"\";\n    size_t len = strlen(base);\n    size_t s0 = ahoy_string_snap(base, len, a < 0 ? 0 : (size_t)a);\n    size_t s1 = ahoy_string_snap(base, len, b < 0 ? 0 : (size_t)b);\n    if (s1 < s0) s1 = s0;\n    char* out = ahoy_checked_malloc(ahoy_checked_add(len - (s1 - s0), 1));\n    memcpy(out, base, s0);\n    memcpy(out + s0, base + s1, len - s1 + 1);\n    return out;\n}\n",
	},
	"utf8_len": {
		Name: "ahoy_string_utf8_len", Category: "string", MethodName: "utf8_len", ReturnType: "int",
		Params: "s:string", Doc: "Unicode character count (lead bytes); byte_len counts bytes",
		Code: "int ahoy_string_utf8_len(const char* text) {\n    const char* s = text ? text : \"\";\n    int n = 0;\n    for (; *s; s++) if (((unsigned char)*s & 0xC0) != 0x80) n++;\n    return n;\n}\n",
	},
	"codepoint_len": {
		Name: "ahoy_string_codepoint_len", Category: "string", MethodName: "codepoint_len", ReturnType: "int",
		Params: "s:string", Doc: "Number of Unicode codepoints (same as utf8_len; invalid bytes count once)",
	},
	"codepoint_at": {
		Name: "ahoy_string_codepoint_at", Category: "string", MethodName: "codepoint_at", ReturnType: "int",
		Params: "s:string, i:int", Doc: "Unicode codepoint at codepoint index i, or -1 out of range/invalid",
	},
	"codepoint_slice": {
		Name: "ahoy_string_codepoint_slice", Category: "string", MethodName: "codepoint_slice", ReturnType: "string",
		Params: "s:string, a:int, b:int", Doc: "Slice [a,b) by Unicode codepoint index",
	},
	"grapheme_len": {
		Name: "ahoy_string_grapheme_len", Category: "string", MethodName: "grapheme_len", ReturnType: "int",
		Params: "s:string", Doc: "Number of extended grapheme clusters (combining marks, ZWJ emoji, flags)",
	},
	"grapheme_at": {
		Name: "ahoy_string_grapheme_at", Category: "string", MethodName: "grapheme_at", ReturnType: "string",
		Params: "s:string, i:int", Doc: "Extended grapheme cluster at index i (empty when out of range)",
	},
	"grapheme_slice": {
		Name: "ahoy_string_grapheme_slice", Category: "string", MethodName: "grapheme_slice", ReturnType: "string",
		Params: "s:string, a:int, b:int", Doc: "Slice [a,b) by extended grapheme cluster index",
	},
	"graphemes": {
		Name: "ahoy_string_graphemes", Category: "string", MethodName: "graphemes", ReturnType: "array[string]",
		Params: "s:string", Doc: "Split into an array of extended grapheme clusters",
	},
	"reverse_graphemes": {
		Name: "ahoy_string_reverse_graphemes", Category: "string", MethodName: "reverse_graphemes", ReturnType: "string",
		Params: "s:string", Doc: "Reverse a string by extended grapheme cluster (keeps combining marks/emoji intact)",
	},
	"is_valid_utf8": {
		Name: "ahoy_string_is_valid_utf8", Category: "string", MethodName: "is_valid_utf8", ReturnType: "bool",
		Params: "s:string", Doc: "True when the string is well-formed UTF-8",
	},
	"upper_unicode": {
		Name: "ahoy_string_upper_unicode", Category: "string", MethodName: "upper_unicode", ReturnType: "string",
		Params: "s:string", Doc: "Unicode-aware uppercase for ASCII, Latin, Greek and Cyrillic",
	},
	"lower_unicode": {
		Name: "ahoy_string_lower_unicode", Category: "string", MethodName: "lower_unicode", ReturnType: "string",
		Params: "s:string", Doc: "Unicode-aware lowercase for ASCII, Latin, Greek and Cyrillic",
	},
}

// BuiltinFuncs contains built-in function definitions
var BuiltinFuncs = map[string]StdlibFunc{
	"print":                   {Name: "print", Category: "builtin", MethodName: "print", ReturnType: "void", Params: "value:generic", Doc: "Prints a value to stdout"},
	"length":                  {Name: "length", Category: "builtin", MethodName: "length", ReturnType: "int", Params: "value:generic", Doc: "Returns the length of an array, string, dict, buffer or view (methods: x.length())"},
	"log":                     {Name: "log", Category: "builtin", MethodName: "log", ReturnType: "void", Params: "value:generic", Doc: "Logs a value with debug formatting"},
	"panic":                   {Name: "panic", Category: "builtin", MethodName: "panic", ReturnType: "void", Params: "message:string", Doc: "Terminates with error message"},
	"assert":                  {Name: "assert", Category: "builtin", MethodName: "assert", ReturnType: "void", Params: "condition:bool, message:string", Doc: "Asserts condition is true; a failure reports the expression, location and (for simple comparisons) both operand values"},
	"dbg":                     {Name: "dbg", Category: "builtin", MethodName: "dbg", ReturnType: "generic", Params: "value:generic", Doc: "Returns value while writing 'file:line: expr = value' to stderr; silent in -release builds"},
	"test_seed":               {Name: "test_seed", Category: "builtin", MethodName: "test_seed", ReturnType: "int", Params: "", Doc: "The AHOY_TEST_SEED value for this run (0 when unset); use with srand(...) in a test that declares `? seeds: N`"},
	"free":                    {Name: "free", Category: "builtin", MethodName: "free", ReturnType: "void", Params: "ptr:intptr_t", Doc: "Frees heap-allocated memory"},
	"ahoy_wait":               {Name: "ahoy_wait", Category: "builtin", MethodName: "ahoy_wait", ReturnType: "void", Params: "ms:int", Doc: "Joins every task spawned by the current function (implicit at function end). With ms, waits at most that long, then cancels the group and aborts listing the outstanding tasks"},
	"ahoy_task_count":         {Name: "ahoy_task_count", Category: "builtin", MethodName: "ahoy_task_count", ReturnType: "int", Params: "", Doc: "Number of tasks still outstanding in the current implicit group"},
	"ahoy_tasks":              {Name: "ahoy_tasks", Category: "builtin", MethodName: "ahoy_tasks", ReturnType: "string", Params: "", Doc: "Human-readable snapshot of the current task group (queued/running tasks and their spawn sites)"},
	"mutex_new":               {Name: "mutex_new", Category: "builtin", MethodName: "mutex_new", ReturnType: "Mutex", Params: "", Doc: "Allocate a recursive-free (non-recursive) mutex handle; pair with mutex_free"},
	"mutex_lock":              {Name: "mutex_lock", Category: "builtin", MethodName: "mutex_lock", ReturnType: "void", Params: "m:Mutex", Doc: "Block until the mutex is held"},
	"mutex_unlock":            {Name: "mutex_unlock", Category: "builtin", MethodName: "mutex_unlock", ReturnType: "void", Params: "m:Mutex", Doc: "Release the mutex"},
	"mutex_trylock":           {Name: "mutex_trylock", Category: "builtin", MethodName: "mutex_trylock", ReturnType: "bool", Params: "m:Mutex", Doc: "Try to acquire the mutex without blocking"},
	"mutex_free":              {Name: "mutex_free", Category: "builtin", MethodName: "mutex_free", ReturnType: "void", Params: "m:Mutex", Doc: "Destroy and free an unlocked mutex"},
	"atomic_new":              {Name: "atomic_new", Category: "builtin", MethodName: "atomic_new", ReturnType: "Atomic", Params: "initial:i64", Doc: "Allocate a 64-bit atomic counter"},
	"atomic_load":             {Name: "atomic_load", Category: "builtin", MethodName: "atomic_load", ReturnType: "i64", Params: "a:Atomic", Doc: "Atomically load the 64-bit value"},
	"atomic_store":            {Name: "atomic_store", Category: "builtin", MethodName: "atomic_store", ReturnType: "void", Params: "a:Atomic, v:i64", Doc: "Atomically store a 64-bit value"},
	"atomic_add":              {Name: "atomic_add", Category: "builtin", MethodName: "atomic_add", ReturnType: "i64", Params: "a:Atomic, delta:i64", Doc: "Atomically add and return the new value"},
	"atomic_sub":              {Name: "atomic_sub", Category: "builtin", MethodName: "atomic_sub", ReturnType: "i64", Params: "a:Atomic, delta:i64", Doc: "Atomically subtract and return the new value"},
	"atomic_exchange":         {Name: "atomic_exchange", Category: "builtin", MethodName: "atomic_exchange", ReturnType: "i64", Params: "a:Atomic, v:i64", Doc: "Atomically replace and return the old value"},
	"atomic_compare_exchange": {Name: "atomic_compare_exchange", Category: "builtin", MethodName: "atomic_compare_exchange", ReturnType: "bool", Params: "a:Atomic, expected:i64, desired:i64", Doc: "Atomically replace when equal to expected; returns whether it swapped"},
	"atomic_free":             {Name: "atomic_free", Category: "builtin", MethodName: "atomic_free", ReturnType: "void", Params: "a:Atomic", Doc: "Destroy and free an atomic"},
	"channel_new":             {Name: "channel_new", Category: "builtin", MethodName: "channel_new", ReturnType: "Channel", Params: "capacity:int", Doc: "Allocate a bounded blocking channel (capacity >= 1)"},
	"channel_send":            {Name: "channel_send", Category: "builtin", MethodName: "channel_send", ReturnType: "bool", Params: "c:Channel, value:i64", Doc: "Blocking send; returns false when the channel is closed"},
	"channel_try_send":        {Name: "channel_try_send", Category: "builtin", MethodName: "channel_try_send", ReturnType: "bool", Params: "c:Channel, value:i64", Doc: "Non-blocking send; false when full or closed"},
	"channel_recv":            {Name: "channel_recv", Category: "builtin", MethodName: "channel_recv", ReturnType: "i64", Params: "c:Channel", Doc: "Blocking receive; returns 0 after close and drain"},
	"channel_try_recv":        {Name: "channel_try_recv", Category: "builtin", MethodName: "channel_try_recv", ReturnType: "bool", Params: "c:Channel", Doc: "Non-blocking receive; on success read the value with channel_last"},
	"channel_last":            {Name: "channel_last", Category: "builtin", MethodName: "channel_last", ReturnType: "i64", Params: "c:Channel", Doc: "Value produced by the most recent receive"},
	"channel_close":           {Name: "channel_close", Category: "builtin", MethodName: "channel_close", ReturnType: "void", Params: "c:Channel", Doc: "Close the channel and wake blocked senders/receivers"},
	"channel_len":             {Name: "channel_len", Category: "builtin", MethodName: "channel_len", ReturnType: "int", Params: "c:Channel", Doc: "Number of buffered values"},
	"channel_is_closed":       {Name: "channel_is_closed", Category: "builtin", MethodName: "channel_is_closed", ReturnType: "bool", Params: "c:Channel", Doc: "Whether the channel has been closed"},
	"channel_free":            {Name: "channel_free", Category: "builtin", MethodName: "channel_free", ReturnType: "void", Params: "c:Channel", Doc: "Destroy and free a closed channel"},
	"read_json":               {Name: "read_json", Category: "builtin", MethodName: "read_json", ReturnType: "json, error", Params: "filename:string", Doc: "Reads and parses a JSON file; second result is null on success, a message on failure"},
	"write_json":              {Name: "write_json", Category: "builtin", MethodName: "write_json", ReturnType: "string", Params: "filename:string, data:json", Doc: "Writes JSON to file"},
	"typeof":                  {Name: "typeof", Category: "builtin", MethodName: "typeof", ReturnType: "string", Params: "value:generic", Doc: "Returns type as string"},
	"str":                     {Name: "str", Category: "builtin", MethodName: "str", ReturnType: "string", Params: "value:generic", Doc: "Converts to string"},
	"int":                     {Name: "int", Category: "builtin", MethodName: "int", ReturnType: "int", Params: "value:generic", Doc: "Converts to integer"},
	"float":                   {Name: "float", Category: "builtin", MethodName: "float", ReturnType: "float", Params: "value:generic", Doc: "Converts to float"},
	"f32":                     {Name: "f32", Category: "builtin", MethodName: "f32", ReturnType: "f32", Params: "value:generic", Doc: "Narrows to 4-byte float"},
	"i8":                      {Name: "i8", Category: "builtin", MethodName: "i8", ReturnType: "i8", Params: "value:generic", Doc: "Casts to a signed 8-bit integer"},
	"u8":                      {Name: "u8", Category: "builtin", MethodName: "u8", ReturnType: "u8", Params: "value:generic", Doc: "Casts to an unsigned 8-bit integer"},
	"i16":                     {Name: "i16", Category: "builtin", MethodName: "i16", ReturnType: "i16", Params: "value:generic", Doc: "Casts to a signed 16-bit integer"},
	"u16":                     {Name: "u16", Category: "builtin", MethodName: "u16", ReturnType: "u16", Params: "value:generic", Doc: "Casts to an unsigned 16-bit integer"},
	"i32":                     {Name: "i32", Category: "builtin", MethodName: "i32", ReturnType: "i32", Params: "value:generic", Doc: "Casts to a signed 32-bit integer"},
	"u32":                     {Name: "u32", Category: "builtin", MethodName: "u32", ReturnType: "u32", Params: "value:generic", Doc: "Casts to an unsigned 32-bit integer"},
	"i64":                     {Name: "i64", Category: "builtin", MethodName: "i64", ReturnType: "i64", Params: "value:generic", Doc: "Casts to a signed 64-bit integer"},
	"u64":                     {Name: "u64", Category: "builtin", MethodName: "u64", ReturnType: "u64", Params: "value:generic", Doc: "Casts to an unsigned 64-bit integer"},
	"buffer":                  {Name: "buffer", Category: "builtin", MethodName: "buffer", ReturnType: "buffer[f32]", Params: "n:int", Doc: "Allocates a zeroed flat buffer[f32] of length n"},
	"buffer_int":              {Name: "buffer_int", Category: "builtin", MethodName: "buffer_int", ReturnType: "buffer[int]", Params: "n:int", Doc: "Allocates a zeroed flat buffer[int] of length n"},
	"from_code":               {Name: "from_code", Category: "builtin", MethodName: "from_code", ReturnType: "string", Params: "code:int", Doc: "Encodes a Unicode codepoint as UTF-8 (1-4 bytes; out-of-range yields '?')"},
	"grow":                    {Name: "grow", Category: "builtin", MethodName: "grow", ReturnType: "buffer", Params: "buf:buffer, n:int", Doc: "Returns a new buffer of length n with the first elements copied over"},
	"to_bytes":                {Name: "to_bytes", Category: "builtin", MethodName: "to_bytes", ReturnType: "array", Params: "buf:buffer", Doc: "Serializes a buffer[f32] to an array[int] image: LE u32 count followed by LE float32 bytes"},
	"from_bytes":              {Name: "from_bytes", Category: "builtin", MethodName: "from_bytes", ReturnType: "buffer[f32]", Params: "bytes:array", Doc: "Rebuilds a buffer[f32] from an image, verifying framing exactly; corrupt images yield an empty buffer"},
	"from_bytes_int":          {Name: "from_bytes_int", Category: "builtin", MethodName: "from_bytes_int", ReturnType: "buffer[int]", Params: "bytes:array", Doc: "Rebuilds a buffer[int] from an image, verifying framing and lane exactly; corrupt images yield an empty buffer"},
	"from_bytes_ok":           {Name: "from_bytes_ok", Category: "builtin", MethodName: "from_bytes_ok", ReturnType: "bool", Params: "bytes:array", Doc: "Verifies a to_bytes image (length, count, tags, ranges) without rebuilding it"},
	"input":                   {Name: "input", Category: "builtin", MethodName: "input", ReturnType: "string", Params: "prompt:string", Doc: "Reads input from stdin"},
	"sleep":                   {Name: "sleep", Category: "builtin", MethodName: "sleep", ReturnType: "void", Params: "milliseconds:int", Doc: "Pauses execution"},
	"exit":                    {Name: "exit", Category: "builtin", MethodName: "exit", ReturnType: "void", Params: "code:int", Doc: "Exits with code"},
	"rand":                    {Name: "rand", Category: "builtin", MethodName: "rand", ReturnType: "int", Params: "", Doc: "Returns random integer"},
	"rand_range":              {Name: "rand_range", Category: "builtin", MethodName: "rand_range", ReturnType: "int", Params: "min:int, max:int", Doc: "Returns random integer in range (inclusive)"},
	"randi":                   {Name: "randi", Category: "builtin", MethodName: "randi", ReturnType: "int", Params: "lo:int, hi:int", Doc: "Random integer in [lo, hi] (inclusive)"},
	"randf":                   {Name: "randf", Category: "builtin", MethodName: "randf", ReturnType: "float", Params: "lo:float, hi:float", Doc: "Random float in [lo, hi]"},
	// The math builtins.
	"abs":   {Name: "abs", Category: "builtin", MethodName: "abs", ReturnType: "float", Params: "x:float", Doc: "The absolute value"},
	"min":   {Name: "min", Category: "builtin", MethodName: "min", ReturnType: "float", Params: "a:float, b:float", Doc: "The smaller of two numbers"},
	"max":   {Name: "max", Category: "builtin", MethodName: "max", ReturnType: "float", Params: "a:float, b:float", Doc: "The larger of two numbers"},
	"clamp": {Name: "clamp", Category: "builtin", MethodName: "clamp", ReturnType: "float", Params: "x:float, lo:float, hi:float", Doc: "Keeps a number between a low and a high bound"},
	"lerp":  {Name: "lerp", Category: "builtin", MethodName: "lerp", ReturnType: "float", Params: "a:float, b:float, t:float", Doc: "Interpolates between two numbers (t from 0 to 1)"},
	"sign":  {Name: "sign", Category: "builtin", MethodName: "sign", ReturnType: "int", Params: "x:float", Doc: "-1, 0 or 1, the sign of a number"},
	"floor": {Name: "floor", Category: "builtin", MethodName: "floor", ReturnType: "float", Params: "x:float", Doc: "The largest whole number not above x"},
	"ceil":  {Name: "ceil", Category: "builtin", MethodName: "ceil", ReturnType: "float", Params: "x:float", Doc: "The smallest whole number not below x"},
	"round": {Name: "round", Category: "builtin", MethodName: "round", ReturnType: "float", Params: "x:float", Doc: "The nearest whole number"},
	"sqrt":  {Name: "sqrt", Category: "builtin", MethodName: "sqrt", ReturnType: "float", Params: "x:float", Doc: "The square root"},
	"pow":   {Name: "pow", Category: "builtin", MethodName: "pow", ReturnType: "float", Params: "x:float, y:float", Doc: "x raised to the power y"},
	"hypot": {Name: "hypot", Category: "builtin", MethodName: "hypot", ReturnType: "float", Params: "x:float, y:float", Doc: "The length of the hypotenuse of a right triangle"},
	"mod":   {Name: "mod", Category: "builtin", MethodName: "mod", ReturnType: "float", Params: "x:float, y:float", Doc: "The remainder of x divided by y"},
	"sin":   {Name: "sin", Category: "builtin", MethodName: "sin", ReturnType: "float", Params: "x:float", Doc: "The sine of x (radians)"},
	"cos":   {Name: "cos", Category: "builtin", MethodName: "cos", ReturnType: "float", Params: "x:float", Doc: "The cosine of x (radians)"},
	"tan":   {Name: "tan", Category: "builtin", MethodName: "tan", ReturnType: "float", Params: "x:float", Doc: "The tangent of x (radians)"},
	"stats_mean": {
		Name: "stats_mean", Category: "builtin", MethodName: "mean", ReturnType: "float",
		Params: "xs:array", Doc: "Arithmetic mean of the numeric elements of an array (0 for empty)",
		Code: `double ahoy_stats_mean(AhoyArray* xs) {
    if (xs == NULL || xs->length == 0) return 0.0;
    double sum = 0.0;
    size_t n = 0;
    for (size_t i = 0; i < xs->length; i++) {
        AhoyValueType t = xs->types ? xs->types[i] : AHOY_TYPE_INT;
        if (t == AHOY_TYPE_INT) sum += (double)(intptr_t)xs->data[i];
        else if (t == AHOY_TYPE_FLOAT && xs->data[i]) sum += *(double*)(intptr_t)xs->data[i];
        else continue;
        n++;
    }
    return n ? sum / (double)n : 0.0;
}
`,
	},
	"stats_median": {
		Name: "stats_median", Category: "builtin", MethodName: "median", ReturnType: "float",
		Params: "xs:array", Doc: "Median of the numeric elements of an array (0 for empty)",
		Code: `static int ahoy_stats_cmp_double(const void* a, const void* b) {
    double x = *(const double*)a, y = *(const double*)b;
    return x < y ? -1 : (x > y ? 1 : 0);
}

double ahoy_stats_median(AhoyArray* xs) {
    if (xs == NULL || xs->length == 0) return 0.0;
    double* nums = (double*)ahoy_checked_malloc(ahoy_checked_mul((size_t)xs->length, sizeof(double)));
    size_t n = 0;
    for (size_t i = 0; i < xs->length; i++) {
        AhoyValueType t = xs->types ? xs->types[i] : AHOY_TYPE_INT;
        if (t == AHOY_TYPE_INT) nums[n++] = (double)(intptr_t)xs->data[i];
        else if (t == AHOY_TYPE_FLOAT && xs->data[i]) nums[n++] = *(double*)(intptr_t)xs->data[i];
    }
    if (n == 0) { free(nums); return 0.0; }
    qsort(nums, n, sizeof(double), ahoy_stats_cmp_double);
    double result = (n % 2) ? nums[n / 2] : (nums[n / 2 - 1] + nums[n / 2]) / 2.0;
    free(nums);
    return result;
}
`,
	},
	"stats_mode": {
		Name: "stats_mode", Category: "builtin", MethodName: "mode", ReturnType: "array",
		Params: "xs:array", Doc: "Most frequent value(s) of an array, as an array preserving the original types",
		Code: `static int ahoy_stats_same(AhoyArray* xs, size_t i, size_t j) {
    AhoyValueType ti = xs->types ? xs->types[i] : AHOY_TYPE_INT;
    AhoyValueType tj = xs->types ? xs->types[j] : AHOY_TYPE_INT;
    if (ti != tj) return 0;
    if (xs->data[i] == xs->data[j]) return 1;
    if (ti == AHOY_TYPE_STRING)
        return strcmp((const char*)(intptr_t)xs->data[i], (const char*)(intptr_t)xs->data[j]) == 0;
    if (ti == AHOY_TYPE_FLOAT)
        return *(double*)(intptr_t)xs->data[i] == *(double*)(intptr_t)xs->data[j];
    return 0;
}

AhoyArray* ahoy_stats_mode(AhoyArray* xs) {
    AhoyArray* out = ahoy_array_new_shell(NULL, 0, AHOY_TYPE_INT, 0, 0);
    if (xs == NULL || xs->length == 0) return out;
    size_t best = 0;
    for (size_t i = 0; i < xs->length; i++) {
        size_t count = 0;
        for (size_t j = 0; j < xs->length; j++)
            if (ahoy_stats_same(xs, i, j)) count++;
        if (count > best) best = count;
    }
    if (best == 0) return out;
    for (size_t i = 0; i < xs->length; i++) {
        size_t count = 0;
        for (size_t j = 0; j < xs->length; j++)
            if (ahoy_stats_same(xs, i, j)) count++;
        if (count != best) continue;
        AhoyValueType t = xs->types ? xs->types[i] : AHOY_TYPE_INT;
        if (out->length == out->capacity) {
            out->capacity = out->capacity == 0 ? 4 : out->capacity * 2;
            out->data = (intptr_t*)ahoy_checked_realloc(out->data, ahoy_checked_mul((size_t)out->capacity, sizeof(intptr_t)));
            out->types = (AhoyValueType*)ahoy_checked_realloc(out->types, ahoy_checked_mul((size_t)out->capacity, sizeof(AhoyValueType)));
        }
        out->data[out->length] = (intptr_t)ahoy_dict_copy_value((void*)(intptr_t)xs->data[i], t);
        out->types[out->length] = t;
        out->length++;
    }
    return out;
}
`,
	},
	"stats_head": {
		Name: "stats_head", Category: "builtin", MethodName: "head", ReturnType: "array",
		Params: "xs:array, n:int", Doc: "First n elements of an array, preserving element types",
		Code: `AhoyArray* ahoy_stats_head(AhoyArray* xs, int n) {
    AhoyArray* out = ahoy_array_new_shell(NULL, 0, AHOY_TYPE_INT, 0, 0);
    if (xs == NULL || n <= 0) return out;
    size_t limit = (size_t)n < xs->length ? (size_t)n : xs->length;
    for (size_t i = 0; i < limit; i++) {
        AhoyValueType t = xs->types ? xs->types[i] : AHOY_TYPE_INT;
        if (out->length == out->capacity) {
            out->capacity = out->capacity == 0 ? 4 : out->capacity * 2;
            out->data = (intptr_t*)ahoy_checked_realloc(out->data, ahoy_checked_mul((size_t)out->capacity, sizeof(intptr_t)));
            out->types = (AhoyValueType*)ahoy_checked_realloc(out->types, ahoy_checked_mul((size_t)out->capacity, sizeof(AhoyValueType)));
        }
        out->data[out->length] = (intptr_t)ahoy_dict_copy_value((void*)(intptr_t)xs->data[i], t);
        out->types[out->length] = t;
        out->length++;
    }
    return out;
}
`,
	},
	"asin":     {Name: "asin", Category: "builtin", MethodName: "asin", ReturnType: "float", Params: "x:float", Doc: "The arcsine of x, in radians (clamped to [-1, 1])"},
	"acos":     {Name: "acos", Category: "builtin", MethodName: "acos", ReturnType: "float", Params: "x:float", Doc: "The arccosine of x, in radians (clamped to [-1, 1])"},
	"atan":     {Name: "atan", Category: "builtin", MethodName: "atan", ReturnType: "float", Params: "x:float", Doc: "The arctangent of x, in radians"},
	"atan2":    {Name: "atan2", Category: "builtin", MethodName: "atan2", ReturnType: "float", Params: "y:float, x:float", Doc: "The angle of (x, y), in radians (-pi to pi)"},
	"fmod":     {Name: "fmod", Category: "builtin", MethodName: "fmod", ReturnType: "float", Params: "x:float, y:float", Doc: "The floating-point remainder of x divided by y"},
	"ln":       {Name: "ln", Category: "builtin", MethodName: "ln", ReturnType: "float", Params: "x:float", Doc: "The natural logarithm of x (0 when x is not positive)"},
	"exp":      {Name: "exp", Category: "builtin", MethodName: "exp", ReturnType: "float", Params: "x:float", Doc: "e raised to the power x"},
	"time_now": {Name: "time_now", Category: "builtin", MethodName: "time_now", ReturnType: "float", Params: "", Doc: "Seconds since the program started (CPU time, monotonic)"},
	// The geometry builtins.
	"rect_contains":   {Name: "rect_contains", Category: "builtin", MethodName: "rect_contains", ReturnType: "bool", Params: "x:float, y:float, rx:float, ry:float, rw:float, rh:float", Doc: "Is the point inside the rectangle"},
	"rect_intersects": {Name: "rect_intersects", Category: "builtin", MethodName: "rect_intersects", ReturnType: "bool", Params: "ax:float, ay:float, aw:float, ah:float, bx:float, by:float, bw:float, bh:float", Doc: "Do two rectangles overlap"},
	// Paths: pure string shaping, no syscalls. Both separators are
	// understood, so the same code works on Linux and Windows.
	"path_join":      {Name: "path_join", Category: "builtin", MethodName: "path_join", ReturnType: "string", Params: "a:string, b:string", Doc: "Joins two path parts with exactly one separator"},
	"path_parent":    {Name: "path_parent", Category: "builtin", MethodName: "path_parent", ReturnType: "string", Params: "path:string", Doc: "One directory up: 'a/b/c' -> 'a/b', 'a' -> '.', '' -> '.'"},
	"path_name":      {Name: "path_name", Category: "builtin", MethodName: "path_name", ReturnType: "string", Params: "path:string", Doc: "Final component: 'a/b/c' -> 'c'"},
	"path_ends_with": {Name: "path_ends_with", Category: "builtin", MethodName: "path_ends_with", ReturnType: "bool", Params: "path:string, suffix:string", Doc: "Does the path end with the suffix (extension check)"},
	// Filesystem: stat/dir/file syscalls behind bools and fresh strings.
	// fs_list returns names only (parallel to atoy's cached listing);
	// join with the dir for full paths. Missing/unreadable inputs yield
	// false, -1/0 or "" — never null.
	"fs_exists":    {Name: "fs_exists", Category: "builtin", MethodName: "fs_exists", ReturnType: "bool", Params: "path:string", Doc: "Does the path exist (file or directory)"},
	"fs_is_dir":    {Name: "fs_is_dir", Category: "builtin", MethodName: "fs_is_dir", ReturnType: "bool", Params: "path:string", Doc: "Is the path an existing directory"},
	"fs_mkdir":     {Name: "fs_mkdir", Category: "builtin", MethodName: "fs_mkdir", ReturnType: "bool", Params: "path:string", Doc: "Creates one directory; false when it exists or fails"},
	"fs_mkdirp":    {Name: "fs_mkdirp", Category: "builtin", MethodName: "fs_mkdirp", ReturnType: "bool", Params: "path:string", Doc: "Creates a directory and every missing parent (mkdir -p)"},
	"fs_write":     {Name: "fs_write", Category: "builtin", MethodName: "fs_write", ReturnType: "bool", Params: "path:string, text:string", Doc: "Writes text to a file, truncating; false on failure"},
	"fs_remove":    {Name: "fs_remove", Category: "builtin", MethodName: "fs_remove", ReturnType: "bool", Params: "path:string", Doc: "Removes a file or an empty directory"},
	"fs_copy":      {Name: "fs_copy", Category: "builtin", MethodName: "fs_copy", ReturnType: "bool", Params: "src:string, dst:string", Doc: "Copies a file byte for byte; a failed copy removes the partial dst"},
	"fs_rename":    {Name: "fs_rename", Category: "builtin", MethodName: "fs_rename", ReturnType: "bool", Params: "from:string, to:string", Doc: "Renames (moves) a file or directory"},
	"fs_list":      {Name: "fs_list", Category: "builtin", MethodName: "fs_list", ReturnType: "array[string]", Params: "dir:string", Doc: "Sorted entry names of a directory (directories first); empty when unreadable"},
	"fs_mtime":     {Name: "fs_mtime", Category: "builtin", MethodName: "fs_mtime", ReturnType: "int", Params: "path:string", Doc: "Modification time (seconds since epoch); 0 when unknown"},
	"fs_read_text": {Name: "fs_read_text", Category: "builtin", MethodName: "fs_read_text", ReturnType: "string", Params: "path:string", Doc: "Reads a whole text file; '' when missing or unreadable (never null)"},
	"str_hash":     {Name: "str_hash", Category: "builtin", MethodName: "str_hash", ReturnType: "int", Params: "s:string", Doc: "FNV-1a string hash, masked positive (0..2^31-1); stable across runs, for hash tables and change signatures"},
	// Binary file I/O: byte arrays in, byte arrays out. The array is a
	// fresh heap allocation (caller-owned like fs_list); missing files
	// yield an empty array / false.
	"fs_read_bytes":   {Name: "fs_read_bytes", Category: "builtin", MethodName: "fs_read_bytes", ReturnType: "array[int]", Params: "path:string", Doc: "Reads a whole file as bytes (array[int]); empty when missing/unreadable"},
	"fs_write_bytes":  {Name: "fs_write_bytes", Category: "builtin", MethodName: "fs_write_bytes", ReturnType: "bool", Params: "path:string, bytes:array[int]", Doc: "Writes bytes (array[int]) to a file, truncating; false on failure"},
	"bytes_to_string": {Name: "bytes_to_string", Category: "builtin", MethodName: "bytes_to_string", ReturnType: "string", Params: "bytes:array[int]", Doc: "Builds a string from raw bytes (each element 0..255); fresh copy"},
	"string_to_bytes": {Name: "string_to_bytes", Category: "builtin", MethodName: "string_to_bytes", ReturnType: "array[int]", Params: "text:string", Doc: "Raw UTF-8 bytes of a string as array[int]"},
	// Synchronous command capture for tools (lint output, version probes).
	// Unlike spawn_detached this waits for EOF before returning.
	"exec_capture":  {Name: "exec_capture", Category: "builtin", MethodName: "exec_capture", ReturnType: "string", Params: "cmd:string", Doc: "Runs cmd through sh and returns merged stdout+stderr (capped 1 MiB); '' on failure"},
	"shell_quote":   {Name: "shell_quote", Category: "builtin", MethodName: "shell_quote", ReturnType: "string", Params: "text:string", Doc: "Single-quotes a string for /bin/sh (safe with spaces and apostrophes)"},
	"clipboard_set": {Name: "clipboard_set", Category: "builtin", MethodName: "clipboard_set", ReturnType: "void", Params: "text:string", Doc: "Copies text to the OS clipboard (raylib/SDL when linked, shell fallback otherwise)"},
	// Raw C pointer access. These are deliberately unchecked low-level
	// operations for FFI buffers, pak records and mesh lanes; keep them in
	// unsafe/known-size code. Index is in elements of the pointed type.
	"ptr_u8_at":   {Name: "ptr_u8_at", Category: "builtin", MethodName: "ptr_u8_at", ReturnType: "int", Params: "p:intptr_t, i:int", Doc: "Read byte i through a raw pointer (0 when p is null)"},
	"ptr_set_u8":  {Name: "ptr_set_u8", Category: "builtin", MethodName: "ptr_set_u8", ReturnType: "void", Params: "p:intptr_t, i:int, v:int", Doc: "Write a byte through a raw pointer"},
	"ptr_i32_at":  {Name: "ptr_i32_at", Category: "builtin", MethodName: "ptr_i32_at", ReturnType: "int", Params: "p:intptr_t, i:int", Doc: "Read a 4-byte int lane through a raw pointer"},
	"ptr_set_i32": {Name: "ptr_set_i32", Category: "builtin", MethodName: "ptr_set_i32", ReturnType: "void", Params: "p:intptr_t, i:int, v:int", Doc: "Write a 4-byte int lane through a raw pointer"},
	"ptr_f32_at":  {Name: "ptr_f32_at", Category: "builtin", MethodName: "ptr_f32_at", ReturnType: "float", Params: "p:intptr_t, i:int", Doc: "Read a float lane through a raw pointer"},
	"ptr_set_f32": {Name: "ptr_set_f32", Category: "builtin", MethodName: "ptr_set_f32", ReturnType: "void", Params: "p:intptr_t, i:int, v:float", Doc: "Write a float lane through a raw pointer"},
	"ptr_i16_at":  {Name: "ptr_i16_at", Category: "builtin", MethodName: "ptr_i16_at", ReturnType: "int", Params: "p:intptr_t, i:int", Doc: "Read a 2-byte short lane through a raw pointer"},
	"ptr_set_i16": {Name: "ptr_set_i16", Category: "builtin", MethodName: "ptr_set_i16", ReturnType: "void", Params: "p:intptr_t, i:int, v:int", Doc: "Write a 2-byte short lane through a raw pointer"},
	"ptr_u16_at":  {Name: "ptr_u16_at", Category: "builtin", MethodName: "ptr_u16_at", ReturnType: "int", Params: "p:intptr_t, i:int", Doc: "Read a 2-byte unsigned short lane through a raw pointer"},
	"ptr_set_u16": {Name: "ptr_set_u16", Category: "builtin", MethodName: "ptr_set_u16", ReturnType: "void", Params: "p:intptr_t, i:int, v:int", Doc: "Write a 2-byte unsigned short lane through a raw pointer"},
	"ptr_u32_at":  {Name: "ptr_u32_at", Category: "builtin", MethodName: "ptr_u32_at", ReturnType: "u32", Params: "p:intptr_t, i:int", Doc: "Read a 4-byte unsigned int lane through a raw pointer"},
	"ptr_set_u32": {Name: "ptr_set_u32", Category: "builtin", MethodName: "ptr_set_u32", ReturnType: "void", Params: "p:intptr_t, i:int, v:int", Doc: "Write a 4-byte unsigned int lane through a raw pointer"},
	"ptr_i64_at":  {Name: "ptr_i64_at", Category: "builtin", MethodName: "ptr_i64_at", ReturnType: "i64", Params: "p:intptr_t, i:int", Doc: "Read an 8-byte long long lane through a raw pointer"},
	"ptr_set_i64": {Name: "ptr_set_i64", Category: "builtin", MethodName: "ptr_set_i64", ReturnType: "void", Params: "p:intptr_t, i:int, v:i64", Doc: "Write an 8-byte long long lane through a raw pointer"},
	"ptr_u64_at":  {Name: "ptr_u64_at", Category: "builtin", MethodName: "ptr_u64_at", ReturnType: "u64", Params: "p:intptr_t, i:int", Doc: "Read an 8-byte unsigned long long lane through a raw pointer"},
	"ptr_set_u64": {Name: "ptr_set_u64", Category: "builtin", MethodName: "ptr_set_u64", ReturnType: "void", Params: "p:intptr_t, i:int, v:u64", Doc: "Write an 8-byte unsigned long long lane through a raw pointer"},
	"ptr_f64_at":  {Name: "ptr_f64_at", Category: "builtin", MethodName: "ptr_f64_at", ReturnType: "float", Params: "p:intptr_t, i:int", Doc: "Read a double lane through a raw pointer"},
	"ptr_set_f64": {Name: "ptr_set_f64", Category: "builtin", MethodName: "ptr_set_f64", ReturnType: "void", Params: "p:intptr_t, i:int, v:float", Doc: "Write a double lane through a raw pointer"},
	"ptr_str_at":  {Name: "ptr_str_at", Category: "builtin", MethodName: "ptr_str_at", ReturnType: "string", Params: "p:intptr_t, i:int", Doc: "Read a char* from a char** table (borrowed, never freed)"},
	"env_get":     {Name: "env_get", Category: "builtin", MethodName: "env_get", ReturnType: "string", Params: "name:string", Doc: "Environment variable value, or '' when unset"},
	// Command line. The generated C main() copies its argc/argv into two
	// globals before running the Ahoy entry point, so these work from any
	// function (not just main) and from every translation unit.
	"argc": {Name: "argc", Category: "builtin", MethodName: "argc", ReturnType: "int", Params: "", Doc: "Number of command-line arguments, including the program name (0 when unavailable)"},
	"argv": {Name: "argv", Category: "builtin", MethodName: "argv", ReturnType: "string", Params: "i:int", Doc: "Command-line argument i as a borrowed string ('' when i is out of range; do not free)"},
	// Go-style flag package. Flags are declared by name with a default and a
	// usage string; parse() reads argv once and the get_* functions look the
	// values up by name. Everything lives in C helper state, so tool code
	// needs no mutable Ahoy globals.
	"flags_str":       {Name: "flags_str", Category: "builtin", MethodName: "flags_str", ReturnType: "void", Params: "name:string, default:string, usage:string", Doc: "Declares a string flag (flags.str); must be called before flags.parse"},
	"flags_int":       {Name: "flags_int", Category: "builtin", MethodName: "flags_int", ReturnType: "void", Params: "name:string, default:int, usage:string", Doc: "Declares an int flag (flags.int)"},
	"flags_bool":      {Name: "flags_bool", Category: "builtin", MethodName: "flags_bool", ReturnType: "void", Params: "name:string, default:bool, usage:string", Doc: "Declares a bool flag (flags.bool); -name alone means true"},
	"flags_float":     {Name: "flags_float", Category: "builtin", MethodName: "flags_float", ReturnType: "void", Params: "name:string, default:float, usage:string", Doc: "Declares a float flag (flags.float)"},
	"flags_parse":     {Name: "flags_parse", Category: "builtin", MethodName: "flags_parse", ReturnType: "bool", Params: "", Doc: "Parses argv for declared flags; false on error or -h/--help (usage is printed). Idempotent"},
	"flags_get_str":   {Name: "flags_get_str", Category: "builtin", MethodName: "flags_get_str", ReturnType: "string", Params: "name:string", Doc: "Value of a declared string flag (borrowed; '' when unknown)"},
	"flags_get_int":   {Name: "flags_get_int", Category: "builtin", MethodName: "flags_get_int", ReturnType: "int", Params: "name:string", Doc: "Value of a declared int flag (default when unknown)"},
	"flags_get_bool":  {Name: "flags_get_bool", Category: "builtin", MethodName: "flags_get_bool", ReturnType: "bool", Params: "name:string", Doc: "Value of a declared bool flag (false when unknown)"},
	"flags_get_float": {Name: "flags_get_float", Category: "builtin", MethodName: "flags_get_float", ReturnType: "float", Params: "name:string", Doc: "Value of a declared float flag (0 when unknown)"},
	"flags_arg":       {Name: "flags_arg", Category: "builtin", MethodName: "flags_arg", ReturnType: "string", Params: "i:int", Doc: "Positional argument i after flag parsing (borrowed; '' out of range)"},
	"flags_narg":      {Name: "flags_narg", Category: "builtin", MethodName: "flags_narg", ReturnType: "int", Params: "", Doc: "Number of positional arguments left after flags"},
	"flags_args":      {Name: "flags_args", Category: "builtin", MethodName: "flags_args", ReturnType: "array[string]", Params: "", Doc: "Fresh array of positional arguments (caller owns it)"},
	"flags_usage":     {Name: "flags_usage", Category: "builtin", MethodName: "flags_usage", ReturnType: "string", Params: "", Doc: "Usage text for all declared flags (fresh string)"},
	// Compiler-friendly arenas. A handle is a small integer; allocations are
	// raw pointers read/written with the ptr_u8_at/ptr_i32_at/ptr_f32_at/
	// ptr_str_at family. Everything dies in one reset() or destroy() call,
	// and marks give scope-like rewinds without per-node bookkeeping.
	"compiler_arena":   {Name: "compiler_arena", Category: "builtin", MethodName: "compiler_arena", ReturnType: "int", Params: "", Doc: "Handle to a lazily created program-wide arena for compiler data (bulk reset between compiles)"},
	"arena_new":        {Name: "arena_new", Category: "builtin", MethodName: "arena_new", ReturnType: "int", Params: "block_size:int", Doc: "Creates a private bump arena; returns a handle (-1 when the handle table is full)"},
	"arena_alloc":      {Name: "arena_alloc", Category: "builtin", MethodName: "arena_alloc", ReturnType: "intptr_t", Params: "h:int, size:int", Doc: "Bump-allocates size bytes (16-byte aligned) from arena h; freed by arena_reset/arena_destroy"},
	"arena_calloc":     {Name: "arena_calloc", Category: "builtin", MethodName: "arena_calloc", ReturnType: "intptr_t", Params: "h:int, n:int, size:int", Doc: "Bump-allocates n*size zeroed bytes from arena h"},
	"arena_realloc":    {Name: "arena_realloc", Category: "builtin", MethodName: "arena_realloc", ReturnType: "intptr_t", Params: "h:int, p:intptr_t, old_size:int, new_size:int", Doc: "Grows/shrinks the last arena allocation in place when possible; otherwise copies"},
	"arena_reset":      {Name: "arena_reset", Category: "builtin", MethodName: "arena_reset", ReturnType: "void", Params: "h:int", Doc: "Frees every allocation in arena h at once but keeps the arena usable"},
	"arena_destroy":    {Name: "arena_destroy", Category: "builtin", MethodName: "arena_destroy", ReturnType: "void", Params: "h:int", Doc: "Releases all arena memory and recycles its handle (compiler_arena is never destroyed)"},
	"arena_mark":       {Name: "arena_mark", Category: "builtin", MethodName: "arena_mark", ReturnType: "int", Params: "h:int", Doc: "Captures an arena position as a small integer mark for scope-style rewinds"},
	"arena_rewind":     {Name: "arena_rewind", Category: "builtin", MethodName: "arena_rewind", ReturnType: "void", Params: "h:int, mark:int", Doc: "Rewinds arena h to a mark taken earlier; invalid marks are ignored"},
	"arena_high_water": {Name: "arena_high_water", Category: "builtin", MethodName: "arena_high_water", ReturnType: "int", Params: "h:int", Doc: "Peak live bytes held by arena h across resets (for compiler memory diagnostics)"},
	"scene_alloc":      {Name: "scene_alloc", Category: "builtin", MethodName: "scene_alloc", ReturnType: "intptr_t", Params: "size:int", Doc: "Bump-allocates from the scene arena (dies at scene switch / program end; never free)"},
	"scene_calloc":     {Name: "scene_calloc", Category: "builtin", MethodName: "scene_calloc", ReturnType: "intptr_t", Params: "n:int, size:int", Doc: "Zeroed bump allocation from the scene arena"},
	// Growable text builders (the ahoy_sb_* pattern, in the language runtime).
	// Handles are small integers; sb_text returns the builder's live buffer,
	// so copy it ("" + sb_text(...)) when it must outlive the next append.
	"sb_new":       {Name: "sb_new", Category: "builtin", MethodName: "sb_new", ReturnType: "int", Params: "", Doc: "Allocates a growable text builder; handle -1 when the pool is full"},
	"sb_add":       {Name: "sb_add", Category: "builtin", MethodName: "sb_add", ReturnType: "void", Params: "h:int, text:string", Doc: "Appends text to a builder"},
	"sb_add_int":   {Name: "sb_add_int", Category: "builtin", MethodName: "sb_add_int", ReturnType: "void", Params: "h:int, value:int", Doc: "Appends an integer in decimal"},
	"sb_add_float": {Name: "sb_add_float", Category: "builtin", MethodName: "sb_add_float", ReturnType: "void", Params: "h:int, value:float", Doc: "Appends a float without trailing zeros (3 decimals max)"},
	"sb_text":      {Name: "sb_text", Category: "builtin", MethodName: "sb_text", ReturnType: "string", Params: "h:int", Doc: "The builder's current text (live buffer, copy before reusing)"},
	"sb_length":    {Name: "sb_length", Category: "builtin", MethodName: "sb_length", ReturnType: "int", Params: "h:int", Doc: "Current length in bytes"},
	"sb_clear":     {Name: "sb_clear", Category: "builtin", MethodName: "sb_clear", ReturnType: "void", Params: "h:int", Doc: "Empties a builder but keeps its allocation"},
	"sb_free":      {Name: "sb_free", Category: "builtin", MethodName: "sb_free", ReturnType: "void", Params: "h:int", Doc: "Releases a builder handle"},
	"sb_save":      {Name: "sb_save", Category: "builtin", MethodName: "sb_save", ReturnType: "bool", Params: "h:int, path:string", Doc: "Writes the builder text to a file; false on failure"},
	// Clock and place: wall-clock string, monotonic milliseconds,
	// and where the program is.
	"clock_string": {Name: "clock_string", Category: "builtin", MethodName: "clock_string", ReturnType: "string", Params: "", Doc: "Local wall-clock time as HH:MM:SS"},
	"clock_ms":     {Name: "clock_ms", Category: "builtin", MethodName: "clock_ms", ReturnType: "float", Params: "", Doc: "Monotonic milliseconds for timing (never goes backwards)"},
	"cwd":          {Name: "cwd", Category: "builtin", MethodName: "cwd", ReturnType: "string", Params: "", Doc: "Current working directory; '' when unknown"},
	"exe_dir":      {Name: "exe_dir", Category: "builtin", MethodName: "exe_dir", ReturnType: "string", Params: "", Doc: "Folder holding the running program; '' when unknown"},
	// Processes: launch, poll, kill. Unix only — on Windows spawn
	// returns -1 and the rest report false (a stub, like atoy's glue).
	"spawn_detached": {Name: "spawn_detached", Category: "builtin", MethodName: "spawn_detached", ReturnType: "int", Params: "cmd:string", Doc: "Runs cmd via sh detached; the child pid, or -1 (Unix only)"},
	"pid_alive":      {Name: "pid_alive", Category: "builtin", MethodName: "pid_alive", ReturnType: "bool", Params: "pid:int", Doc: "Is the detached child still running (always false on Windows)"},
	"proc_kill":      {Name: "proc_kill", Category: "builtin", MethodName: "proc_kill", ReturnType: "bool", Params: "pid:int", Doc: "Terminates the detached child and its group (false on Windows)"},
	"open_folder":    {Name: "open_folder", Category: "builtin", MethodName: "open_folder", ReturnType: "bool", Params: "path:string", Doc: "Reveals the path in the OS file manager"},
	// os.open_file reads a whole text file into lines and closes it before
	// returning. `loop line in lines do` visits each line; `loop ch in line do`
	// visits its characters. The error slot is null on success.
	"open_file": {Name: "open_file", Category: "builtin", MethodName: "open_file", ReturnType: "array[string], error", Params: "path:string", Doc: "Reads a text file into an array of lines; returns (lines, error) with error null on success"},
	// Low-level OS errors for user-authored syscalls (Tier-3 Feature 1).
	"errno":       {Name: "errno", Category: "builtin", MethodName: "errno", ReturnType: "int", Params: "", Doc: "Current errno value (0 when the last syscall succeeded)"},
	"errno_str":   {Name: "errno_str", Category: "builtin", MethodName: "errno_str", ReturnType: "string", Params: "", Doc: "strerror(errno): human-readable OS error (fresh string)"},
	"time_format": {Name: "time_format", Category: "builtin", MethodName: "time_format", ReturnType: "string", Params: "fmt:string", Doc: "strftime local time with fmt (e.g. \"%H:%M:%S\"); fresh string"},
}

// stdlibReturnType reports the declared Ahoy return type of a stdlib
// builtin call, or "" when the builtin is unknown or its result shape is
// context-dependent (multi-value returns like read_json's "json, string",
// "any" results, or the un-laned "buffer" of grow, whose lane the call
// sites resolve from the source buffer instead).
//
// This centralizes the registry so inferType/getValueType/getNodeType
// agree. Previously every builtin without a hardcoded branch inferred
// int, silently truncating floats: x: sin|1.57| declared an int and read
// back 0.
func stdlibReturnType(name string) string {
	fn, ok := BuiltinFuncs[name]
	if !ok {
		return ""
	}
	switch fn.ReturnType {
	case "float", "int", "bool", "string", "void", "array", "dict", "generic", "intptr_t",
		"array[string]", "array[int]", "buffer[f32]", "buffer[int]",
		"i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64", "f32":
		return fn.ReturnType
	}
	return ""
}

// GetAllStdlibFuncs returns all stdlib functions
func GetAllStdlibFuncs() []StdlibFunc {
	var all []StdlibFunc
	for _, f := range ArrayMethods {
		all = append(all, f)
	}
	for _, f := range DictMethods {
		all = append(all, f)
	}
	for _, f := range StringMethods {
		all = append(all, f)
	}
	for _, f := range BuiltinFuncs {
		all = append(all, f)
	}
	return all
}

// GenerateStdlibAhoyFile generates a .ahoy file documenting all stdlib functions
func GenerateStdlibAhoyFile() string {
	output := "? Ahoy Standard Library Reference\n"
	output += "? This file documents all built-in functions and methods\n"
	output += "? Generated automatically from stdlib definitions\n\n"

	// Group by category
	categories := map[string][]StdlibFunc{
		"array":   {},
		"dict":    {},
		"string":  {},
		"builtin": {},
	}

	for _, f := range ArrayMethods {
		categories["array"] = append(categories["array"], f)
	}
	for _, f := range DictMethods {
		categories["dict"] = append(categories["dict"], f)
	}
	for _, f := range StringMethods {
		categories["string"] = append(categories["string"], f)
	}
	for _, f := range BuiltinFuncs {
		categories["builtin"] = append(categories["builtin"], f)
	}

	// Generate API list
	output += "? ========================================\n"
	output += "? API REFERENCE\n"
	output += "? ========================================\n\n"

	// Signature lines are `? `-prefixed doc comments (not code) so this file
	// stays valid Ahoy: editors and `ahoy -lint` parse it cleanly, and the
	// LSP loader strips the marker before reading the signature.
	output += "? Arrays\n"
	for _, f := range categories["array"] {
		output += "? array." + f.MethodName + "|" + f.Params + "| ? -> " + f.ReturnType + "\n"
	}
	output += "\n"

	output += "? Dictionaries\n"
	for _, f := range categories["dict"] {
		output += "? dict." + f.MethodName + "|" + f.Params + "| ? -> " + f.ReturnType + "\n"
	}
	output += "\n"

	output += "? Strings\n"
	for _, f := range categories["string"] {
		output += "? string." + f.MethodName + "|" + f.Params + "| ? -> " + f.ReturnType + "\n"
	}
	output += "\n"

	// Built-ins are grouped the way tools present them: the common ones stay
	// bare, the rest live under a compile-time namespace (math.*, file.*, ...).
	// Keep the "Built-in Functions" header because the LSP loader uses it to
	// set its category; the sub-headers below are documentation only.
	output += "? Built-in Functions\n"
	canonicalToGrouped := map[string]string{} // canonical -> "namespace.alias"
	for _, ns := range ahoy.StdlibNamespaces() {
		aliases := make([]string, 0, len(ahoy.StdlibNamespaceMembers(ns)))
		for alias := range ahoy.StdlibNamespaceMembers(ns) {
			aliases = append(aliases, alias)
		}
		sort.Strings(aliases) // deterministic when two aliases share a canonical name
		for _, alias := range aliases {
			canonical := ahoy.StdlibNamespaceMembers(ns)[alias]
			if _, exists := canonicalToGrouped[canonical]; !exists {
				canonicalToGrouped[canonical] = ns + "." + alias
			}
		}
	}

	grouped := map[string][]StdlibFunc{}
	var core []StdlibFunc
	for _, f := range categories["builtin"] {
		groupedName, ok := canonicalToGrouped[f.Name]
		if !ok {
			core = append(core, f)
			continue
		}
		ns := strings.SplitN(groupedName, ".", 2)[0]
		grouped[ns] = append(grouped[ns], f)
	}

	writeGroup := func(title string, prefix string, funcs []StdlibFunc) {
		if len(funcs) == 0 {
			return
		}
		sort.Slice(funcs, func(i, j int) bool { return funcs[i].Name < funcs[j].Name })
		output += "? " + title + "\n"
		for _, f := range funcs {
			spelling := f.Name
			if prefix != "" {
				spelling = prefix + "." + canonicalToGrouped[f.Name][len(prefix)+1:]
			}
			output += "? " + spelling + "|" + f.Params + "| ? -> " + f.ReturnType + "\n"
		}
		output += "\n"
	}

	writeGroup("Core (no namespace)", "", core)
	writeGroup("Math (math.*)", "math", grouped["math"])
	writeGroup("Time (time.*)", "time", grouped["time"])
	writeGroup("Files and paths (file.*)", "file", grouped["file"])
	writeGroup("Operating system (os.*)", "os", grouped["os"])
	writeGroup("Statistics (stats.*)", "stats", grouped["stats"])
	writeGroup("Random (rand.*)", "rand", grouped["rand"])
	writeGroup("Flags (flags.*)", "flags", grouped["flags"])
	writeGroup("Arenas (arena.*)", "arena", grouped["arena"])
	writeGroup("Standard library (std.*)", "std", grouped["std"])

	// Generate detailed documentation with C implementations
	output += "? ========================================\n"
	output += "? IMPLEMENTATIONS\n"
	output += "? ========================================\n\n"

	for categoryName, funcs := range categories {
		if len(funcs) == 0 {
			continue
		}
		output += "? " + categoryName + " methods\n"
		output += "? ----------------------------------------\n\n"

		for _, f := range funcs {
			output += "? " + f.MethodName + " - " + f.Doc + "\n"
			output += "? Parameters: " + f.Params + "\n"
			output += "? Returns: " + f.ReturnType + "\n"
			output += "? C Implementation:\n"
			// Fence + code stay comments too, so the file parses as Ahoy.
			output += "? `\n"
			for _, cl := range strings.Split(f.Code, "\n") {
				output += "? " + cl + "\n"
			}
			output += "? `\n\n"
		}
	}

	return output
}

// Checked arithmetic builtins (15.6). Registered from the shared width
// metadata so the legacy codegen, stdlibReturnType, and the checker's
// builtin-name table stay in sync.
func init() {
	for _, op := range checkedOps {
		BuiltinFuncs["checked_"+op] = StdlibFunc{
			Name: "checked_" + op, Category: "builtin", MethodName: "checked_" + op,
			ReturnType: "int", Params: "a:int, b:int",
			Doc: "Checked integer " + op + "; traps on overflow or division by zero regardless of -checked-arith",
		}
		BuiltinFuncs["checked_"+op+"_int"] = BuiltinFuncs["checked_"+op]
		for _, w := range checkedWidths {
			name := "checked_" + op + "_" + w.name
			BuiltinFuncs[name] = StdlibFunc{
				Name: name, Category: "builtin", MethodName: name,
				ReturnType: w.name, Params: "a:" + w.name + ", b:" + w.name,
				Doc: "Checked " + w.name + " " + op + "; traps on overflow or division by zero regardless of -checked-arith",
			}
		}
	}
}
