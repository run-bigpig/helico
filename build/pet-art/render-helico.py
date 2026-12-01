"""Render the Helico mascot and pack the desktop pet's WebP assets."""

import argparse
import hashlib
import json
from math import cos, pi, sin
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory

FRAME = 256
ROOT = Path(__file__).resolve().parents[2]
ASSETS = ROOT / "frontend/src/assets/pets/helico"
POSES = (
    "idle", "waiting", "running", "review", "failed", "waving", "jumping", "sit",
    "nap", "hang", "peek", "sprint", "flight-open", "flight-rise", "flight-fold", "flight-glide",
)

WING_COLORS = {
    "amber": ("BA5B18", "F0941A", "FFBA2E", "EB8017", "F99B28", "E77921"),
    "jade": ("286960", "43A68F", "86E0BB", "3BAC91", "65CAAC", "3C9A86"),
}
EDITION = {
    "amber": {
        "id": "helico-butterfly", "version": "2.1.0", "name": {"zh": "袖蝶", "en": "Helico"},
        "description": {
            "zh": "晶亮的琥珀折面翼、暖白陶瓷身体，还有一双会跟着光标看的眼睛。",
            "en": "A ceramic desktop butterfly with faceted amber wings and curious eyes.",
        },
    },
    "jade": {
        "id": "helico-jade", "version": "1.1.0", "name": {"zh": "袖蝶 · 青翎", "en": "Helico · Jade"},
        "description": {
            "zh": "带着碧绿折面翼的袖蝶，保留会追随光标的眼睛和整套桌面动作。",
            "en": "Helico with faceted jade wings, pointer-tracking eyes, and the full desktop animation set.",
        },
    },
}

# Control points follow the upper and lower right wings of the Helico SVG.
UPPER_WING = (
    (70.5, 60), (70.5, 52), (76, 43), (83, 35), (91, 29), (99, 24),
    (107, 21.5), (112, 21), (115.2, 22.2), (117, 25.5), (116.5, 32.5),
    (111, 45.5), (106, 57), (102.5, 61), (97, 63), (74, 64),
)
LOWER_WING = (
    (70.5, 70), (75, 67.5), (88, 67), (95, 67), (99.2, 68.7),
    (100.6, 72), (99.4, 78.7), (96.3, 86.7), (92, 94.3), (88, 100),
    (84.7, 102), (81, 100.1), (76.5, 94), (72.5, 89), (70.5, 82),
)


def pack_assets(frames, destination):
    from PIL import Image

    destination.mkdir(parents=True, exist_ok=True)

    def read(name):
        with Image.open(frames / f"{name}.png") as image:
            return image.convert("RGBA")

    def save(name, image):
        image.save(destination / f"{name}.webp", lossless=True, method=6)

    def atlas(name, names):
        sheet = Image.new("RGBA", (4 * FRAME, (len(names) // 4) * FRAME))
        for index, pose in enumerate(names):
            sprite = read(pose)
            bounds = sprite.getbbox()
            if not bounds or any(edge in (0, FRAME) for edge in bounds):
                raise ValueError(f"{pose} has empty or clipped artwork: {bounds}")
            sheet.paste(sprite, (index % 4 * FRAME, index // 4 * FRAME))
        save(name, sheet)

    atlas("poses", POSES)
    atlas("walk", [f"walk-{index:02d}" for index in range(12)])
    # Keep the eye cleanup plate in the same 288 × 80 format used by community pets.
    save("face", read("face").crop((0, 76, 288, 156)))
    for name in ("typing", "typing-base"):
        save(name, read(name))

    manifest = json.loads((frames / "manifest.json").read_text())
    manifest["assets"] = {}
    for name in ("poses.webp", "walk.webp", "face.webp", "typing.webp", "typing-base.webp"):
        contents = (destination / name).read_bytes()
        manifest["assets"][name] = {"size": len(contents), "sha256": hashlib.sha256(contents).hexdigest()}
    (destination / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n")


def render(folder, model, variant):
    import bpy
    from bpy_extras.object_utils import world_to_camera_view
    from mathutils import Euler, Matrix, Vector

    bpy.ops.object.select_all(action="SELECT")
    bpy.ops.object.delete(use_global=False)

    scene = bpy.context.scene
    scene.render.engine = "CYCLES"
    scene.cycles.samples = 24
    scene.cycles.use_denoising = True
    scene.render.threads_mode = "FIXED"
    scene.render.threads = 8
    scene.render.film_transparent = True
    scene.render.resolution_x = scene.render.resolution_y = FRAME
    scene.render.resolution_percentage = 100
    scene.render.image_settings.color_mode = "RGBA"
    scene.view_settings.view_transform = "AgX"
    scene.view_settings.look = "AgX - Medium Low Contrast"
    scene.world.use_nodes = True
    scene.world.node_tree.nodes["Background"].inputs["Strength"].default_value = .75

    def aim(obj, target):
        obj.rotation_euler = (Vector(target) - obj.location).to_track_quat("-Z", "Y").to_euler()

    bpy.ops.object.camera_add(location=(0, -8, 2.79))
    camera = bpy.context.object
    camera.data.type = "ORTHO"
    camera.data.ortho_scale = 3.30
    aim(camera, (0, 0, 1.56))
    scene.camera = camera
    walk_rotation = Matrix.Rotation(pi * .36, 4, "Z")

    def light(name, location, power, size, rgb):
        data = bpy.data.lights.new(name, "AREA")
        data.energy, data.shape, data.size, data.color = power, "DISK", size, rgb
        lamp = bpy.data.objects.new(name, data)
        scene.collection.objects.link(lamp)
        lamp.location = location
        aim(lamp, (0, 0, 1.3))

    light("Warm softbox", (-3, -4, 6), 390, 5, (1, .93, .84))
    light("Face fill", (3, -4, 2.8), 215, 4.5, (.94, .97, 1))
    light("Lower bounce", (0, -3.6, .95), 85, 4.5, (1, .94, .86))
    light("Wing rim", (1.5, 3, 5), 500, 4, (1, .86, .70))

    def material(name, color, roughness, coat=0, metal=0, subsurface=0):
        def linear(value):
            value /= 255
            return value / 12.92 if value < .04045 else ((value + .055) / 1.055) ** 2.4

        mat = bpy.data.materials.new(name)
        mat.use_nodes = True
        shader = mat.node_tree.nodes["Principled BSDF"]
        rgba = tuple(linear(int(color[i:i + 2], 16)) for i in (0, 2, 4)) + (1,)
        mat.diffuse_color = rgba
        shader.inputs["Base Color"].default_value = rgba
        shader.inputs["Roughness"].default_value = roughness
        shader.inputs["Coat Weight"].default_value = coat
        shader.inputs["Metallic"].default_value = metal
        shader.inputs["Subsurface Weight"].default_value = subsurface
        shader.inputs["Coat Roughness"].default_value = .22
        return mat

    ivory = material("Oat milk ceramic", "F7DAAE", .38, .13, subsurface=.045)
    belly = material("Vanilla satin", "FFE8BF", .53, subsurface=.035)
    limbs = material("Toasted honey", "D98B44", .39, .17)
    feeler = material("Salted caramel", "A95326", .31, .21)
    blush = material("Apricot cheeks", "F0A077", .62, subsurface=.03)
    mouth = material("Cocoa", "63301F", .44)
    eye_white = material("Eye porcelain", "FFF3DD", .37)
    iris = material("Espresso glass", "261515", .15, .48)
    glint = material("Eye catchlight", "FFF4E0", .23)
    edge, rim, upper_light, upper_dark, lower_light, lower_dark = WING_COLORS[variant]
    crystal = [
        material("Wing edge", edge, .28, .44, .12),
        material("Wing rim", rim, .25, .43, .12, .04),
        material("Upper wing | light facet", upper_light, .24, .47, .09, .055),
        material("Upper wing | dark facet", upper_dark, .28, .41, .12, .03),
        material("Lower wing | light facet", lower_light, .25, .41, .11, .045),
        material("Lower wing | dark facet", lower_dark, .29, .38, .11, .047),
    ]
    workstation = [
        material("Workstation | caramel shell", "8B512E", .33, .2, .19),
        material("Workstation | biscuit keys", "FFE4B3", .45),
        material("Workstation | dark amber screen", "473022", .29, .36, .18),
    ]

    rig_objects = bpy.data.collections.new("Helico")
    scene.collection.children.link(rig_objects)

    def keep(obj, name, mat):
        for collection in list(obj.users_collection):
            collection.objects.unlink(obj)
        rig_objects.objects.link(obj)
        obj.name = name
        if mat:
            obj.data.materials.append(mat)
        return obj

    def ball(name, location, scale, mat, rotation=None):
        bpy.ops.mesh.primitive_uv_sphere_add(segments=32, ring_count=20, location=location)
        obj = keep(bpy.context.object, name, mat)
        obj.scale = scale
        if rotation is not None:
            obj.rotation_euler = rotation
        for poly in obj.data.polygons:
            poly.use_smooth = True
        return obj

    def line(name, points, radius, mat):
        data = bpy.data.curves.new(name, "CURVE")
        data.dimensions = "3D"
        data.resolution_u = 16
        data.bevel_depth = radius
        data.bevel_resolution = 4
        data.use_fill_caps = True
        spline = data.splines.new("BEZIER")
        spline.bezier_points.add(len(points) - 1)
        for control, point in zip(spline.bezier_points, points):
            control.co = point
            control.handle_left_type = control.handle_right_type = "AUTO"
        obj = bpy.data.objects.new(name, data)
        rig_objects.objects.link(obj)
        obj.data.materials.append(mat)

    def block(name, point, dimensions, rotation, mat, bevel=.035):
        bpy.ops.mesh.primitive_cube_add(size=1, location=point, rotation=rotation)
        obj = keep(bpy.context.object, name, mat)
        obj.dimensions = dimensions
        bpy.ops.object.transform_apply(location=False, rotation=False, scale=True)
        modifier = obj.modifiers.new("Rounded corners", "BEVEL")
        modifier.width = bevel
        modifier.segments = 4
        obj.modifiers.new("Weighted normals", "WEIGHTED_NORMAL")

    def wing(side, upper, fold, lift):
        outline = UPPER_WING if upper else LOWER_WING
        count = len(outline)
        angle = fold + (0.12 if not upper else 0)
        hinge = .145 * side
        root_z = 1.20 + lift
        center_x, center_z = (.68, .59) if upper else (.53, -.35)

        def point(x, z, depth):
            if not upper:
                x += max(0, -z) * .17
            return (hinge + side * (x * cos(angle) - depth * sin(angle)),
                    .32 + x * sin(angle) + depth * cos(angle), root_z + z)

        rings = []
        for scale, depth in ((1, .015), (.943, -.075), (.96, .067)):
            rings.extend(point(
                center_x + (((x - 70.5) * .0305) - center_x) * scale,
                center_z + (((66 - y) * .031) - center_z) * scale,
                depth,
            ) for x, y in outline)
        # The offset ridge runs toward the wing tip and divides the light and caramel faces.
        ridge = (center_x + .07, center_z + .02)
        vertices = rings + [point(*ridge, -.19 if upper else -.15), point(*ridge, .095)]
        facets = []
        colors = []
        for index in range(count):
            following = (index + 1) % count
            facets.extend((
                (index, following, count + following, count + index),
                (count + index, count + following, 3 * count),
                (following, index, 2 * count + index, 2 * count + following),
                (2 * count + following, 2 * count + index, 3 * count + 1),
            ))
            light_facet = index < (10 if upper else 7)
            face = (2 if light_facet else 3) if upper else (4 if light_facet else 5)
            colors.extend((1, face, 0, 3 if upper else 5))

        # Mirroring reverses winding and the lit side must still point toward the camera.
        if side < 0:
            facets = [tuple(reversed(face)) for face in facets]
        mesh = bpy.data.meshes.new("Carved amber")
        mesh.from_pydata(vertices, [], facets)
        mesh.update()
        obj = bpy.data.objects.new(f"{'Forewing' if upper else 'Hindwing'} {'R' if side > 0 else 'L'}", mesh)
        rig_objects.objects.link(obj)
        for mat in crystal:
            mesh.materials.append(mat)
        for poly, color in zip(mesh.polygons, colors):
            poly.material_index = color

    def project(location):
        coords = world_to_camera_view(scene, camera, Vector(location))
        return {"x": round(coords.x * FRAME, 2), "y": round((1 - coords.y) * FRAME, 2)}

    def eyes(rest, sleepy, eyes_hidden, side_view):
        specs = []
        for side in ((-1,) if side_view else (-1, 1)):
            x = -.174 if side < 0 else .216
            y = -.536 if side < 0 else -.524
            z = 1.63 + rest
            rx = .127 if side < 0 else .119
            ry = .159
            center = project((x, y, z))
            top = project((x, y, z + ry))
            specs.append({**center, "rx": round(rx * FRAME / camera.data.ortho_scale, 2),
                          "ry": round(center["y"] - top["y"], 2), "angle": 0})
            if sleepy:
                line("Closed eyelid", ((x - rx * .72, y - .02, z), (x, y - .047, z - .052),
                                       (x + rx * .72, y - .02, z)), .016, mouth)
            elif not eyes_hidden:
                ball("Eye white", (x, y, z), (rx, .065, ry), eye_white)
                ball("Iris", (x + rx * .19, y - .052, z), (rx * .77, .041, ry * .87), iris)
                ball("Catchlight", (x + rx * .02, y - .091, z + .053), (.025, .013, .03), glint)
                ball("Catchlight pin", (x + rx * .49, y - .086, z - .038), (.011, .009, .011), glint)
        return specs

    def head(rest, sleepy, eyes_hidden, worried, side_view):
        ball("Head", (0, -.12, 1.60 + rest), (.529, .428, .46), ivory)
        for side in (-1, 1):
            tip = (side * .405, -.073, 2.447 + rest)
            line("Antenna", ((side * .23, -.13, 1.97 + rest),
                             (side * .31, -.09, 2.29 + rest), tip), .043, feeler)
            ball("Antenna bead", tip, (.089, .084, .101), crystal[2])
            ball("Cheek", (side * .316, -.439, 1.424 + rest),
                 (.119, .04, .056), blush, Euler((0, .04 * side, side * .48)))
        lip = 1.423 + rest
        center = lip + (.03 if worried else -.035)
        line("Mouth", ((-.070, -.535, lip), (.008, -.55, center), (.085, -.53, lip)), .013, mouth)
        return eyes(rest, sleepy, eyes_hidden, side_view)

    def arm(name, shoulder, elbow, hand):
        line(name, (shoulder, elbow, hand), .073, limbs)
        ball(f"{name} mitten", hand, (.098, .082, .089), ivory)

    def leg(side, rest, stride, sitting=False):
        step = raise_foot = 0
        if stride is not None:
            phase = (stride / pi + (0 if side > 0 else 1)) % 2
            # The planted foot travels backward at the stage's movement speed.
            step = .38 * (1 - 2 * phase) if phase < 1 else .38 * cos(pi * phase)
            raise_foot = max(0, -sin(pi * phase)) * .155
        x = side * (.27 if sitting else .225)
        foot = (x, -.29 if sitting else -.10 + side * .068 - step, (.172 if sitting else .138) + raise_foot)
        line("Leg", ((side * .17, .015, .54 + rest), (x, -.09 - step * .45, .29 + raise_foot * .35), foot),
             .083, limbs)
        ball("Foot", foot, (.154, .165, .119), ivory, Euler((-raise_foot * 2, -.09, 0)))

    def desktop():
        keyboard = Vector((.50, -.65, .32))
        heading = 1.12
        across = Vector((cos(heading), sin(heading), 0))
        forward = Vector((sin(heading), -cos(heading), 0))
        block("Laptop keyboard base", keyboard, (.84, .52, .081), Euler((0, 0, heading)), workstation[0])
        for column in range(6):
            for row in range(3):
                key = keyboard + across * ((column - 2.5) * .114) + forward * ((row - 1) * .091)
                key.z += .048
                block("Key", key, (.085, .063, .018), Euler((0, 0, heading)), workstation[1], .012)
        screen = keyboard + forward * .33 + Vector((0, 0, .30))
        lid = Euler((1.90, 0, heading))
        block("Laptop display", screen, (.84, .58, .079), lid, workstation[0])
        block("Display inset", screen - forward * .041, (.70, .45, .016), lid, workstation[2])
        return keyboard, across, forward

    def clear_character():
        for obj in list(rig_objects.objects):
            bpy.data.objects.remove(obj, do_unlink=True)

    def character(pose, stride=None, typing=False, eyes_hidden=False, no_arms=False):
        sitting = pose in ("sit", "nap") or typing
        resting = -.28 if sitting else 0
        walking = stride is not None
        torso = resting + (.029 * cos(stride * 2) if walking else 0)
        folds = {"waiting": (.37, .26), "failed": (.52, .40), "review": (.22, .14), "sit": (.32, .2),
                 "nap": (.70, .64), "jumping": (.04, .11), "flight-open": (-.15, -.04),
                 "flight-rise": (.44, .56), "flight-fold": (.98, .86), "flight-glide": (.47, .27)}
        left, right = folds.get(pose, (.10, .17))
        if typing:
            left, right = .43, .64
        if walking:
            left = .58 + sin(stride) * .055
            right = .72 - sin(stride) * .055
        for side, fold in ((-1, left), (1, right)):
            for upper in (True, False):
                wing(side, upper, fold, torso if walking else resting * .64)
        ball("Body", (0, .013, .745 + torso), (.365, .304, .515), ivory)
        ball("Chest", (0, -.222, .74 + torso), (.26, .11, .316), belly)
        for side in (-1, 1):
            leg(side, torso, stride, sitting)

        arm_paths = []
        if typing:
            keyboard, across, forward = desktop()
            for side in (-1, 1):
                shoulder = Vector((side * .308, -.225, .95 + torso))
                hand = keyboard + across * (side * .24) - forward * .05
                hand.z += .153 if side < 0 else .143
                elbow = (shoulder.lerp(hand, .54) + Vector((side * .09, -.035, -.022)))
                arm_paths.append((shoulder, elbow, hand))
        else:
            for side in (-1, 1):
                shoulder = (side * .28, -.127, .945 + torso)
                x = side * .381
                motion = cos(stride) * side if walking else 0
                elbow = (x, -.21 + motion * .10, .815 + torso)
                hand = (x, -.29 + motion * .22, .672 + torso + abs(motion) * .04)
                if pose == "waving" and side > 0:
                    elbow, hand = (.49, -.36, 1.018), (.53, -.42, 1.325)
                if pose == "waiting":
                    hand = (side * .199, -.385, .70)
                if pose == "failed":
                    hand = (side * .329, -.27, .56)
                if pose == "review" and side > 0:
                    hand = (.24, -.435, 1.122)
                if pose == "hang":
                    hand = (side * .50, -.35, 1.02)
                if pose.startswith("flight") or pose == "jumping":
                    elbow, hand = (side * .42, -.20, .84), (side * .50, -.24, .94)
                if pose == "sprint":
                    hand = (x + side * .13, -.24, .87)
                arm_paths.append((shoulder, elbow, hand))
        if not no_arms:
            for label, path in zip(("Near arm", "Far arm"), arm_paths):
                arm(label, *path)

        eye_specs = head(torso, pose == "nap", eyes_hidden, pose == "failed", walking)
        neck = Vector((0, -.12, 1.14 + torso))
        if walking:
            bpy.context.view_layer.update()
            for obj in rig_objects.objects:
                obj.matrix_world = walk_rotation @ obj.matrix_world
            neck = walk_rotation @ neck
        face = {"neck": project(neck)}
        if pose != "nap" and not walking:
            face["eyes"] = eye_specs
        return face, arm_paths

    def snapshot(name):
        scene.render.resolution_percentage = 200 if name.startswith("typing") else 100
        scene.render.filepath = str(folder / f"{name}.png")
        bpy.ops.render.render(write_still=True)

    def typing_arm(path):
        from mathutils.geometry import convex_hull_2d

        centers = [project(location) for location in path]
        perimeter = [
            Vector((point["x"] + cos(i * pi / 4) * radius, point["y"] + sin(i * pi / 4) * radius))
            for point, radius in zip(centers, (7.8, 7.4, 9.4)) for i in range(8)
        ]
        contour = [perimeter[i] for i in convex_hull_2d(perimeter)]
        return {"pivot": centers[0], "clip": "M" + "L".join(f"{x:.1f} {y:.1f}" for x, y in contour) + "Z", "lift": 9}

    faces = {}
    for pose in POSES:
        clear_character()
        face, _ = character(pose)
        if not pose.startswith("flight"):
            faces[pose] = face
        if pose == "idle" and model:
            bpy.ops.wm.save_as_mainfile(filepath=str(model))
        snapshot(pose)

    walk_necks = []
    for index in range(12):
        clear_character()
        face, _ = character("idle", stride=index * pi / 6)
        walk_necks.append(face["neck"])
        snapshot(f"walk-{index:02d}")

    clear_character()
    character("idle", eyes_hidden=True)
    snapshot("face")
    clear_character()
    _, arms = character("running", typing=True)
    snapshot("typing")
    clear_character()
    character("running", typing=True, no_arms=True)
    snapshot("typing-base")

    floor = project((0, -.10, .018))["y"]
    manifest = {
        "format": 1, **EDITION[variant],
        "rig": {
            "layout": {"head": {"left": 83, "top": 46, "right": 174, "bottom": 166},
                       "idleNeck": faces["idle"]["neck"], "idleFloor": floor, "walkFloor": floor,
                       "walkNecks": walk_necks, "walkFullFrame": True},
            "faces": faces,
            "eyes": {"model": "textured", "white": "#f6dfbe", "ink": "#5a2f24",
                     "texture": {"column": 0, "x": 0, "y": 76}},
            "armEdge": 100,
            "typing": {"offsetY": 0, "cycleMs": 1500, "near": typing_arm(arms[0]), "far": typing_arm(arms[1])},
        },
    }
    (folder / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False))


def main():
    if "bpy" in sys.modules:
        args = sys.argv[sys.argv.index("--") + 1:]
        render(Path(args[0]), Path(args[2]) if len(args) > 2 else None, args[1])
        return

    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--blender", default="blender")
    parser.add_argument("--out", type=Path)
    parser.add_argument("--variant", choices=WING_COLORS, default="amber")
    parser.add_argument("--release", type=Path, help="Write the edition ZIP, preview and catalog to this directory")
    parser.add_argument("--model", type=Path, help="Also save an editable .blend file in the idle pose")
    parser.add_argument("--frames", type=Path, help="Keep the full-resolution PNG frames in this directory")
    options = parser.parse_args()
    if options.variant != "amber" and options.out is None:
        parser.error("a community edition requires --out")
    if options.release and options.variant == "amber":
        parser.error("select a community edition to create release assets")
    with TemporaryDirectory(prefix="helico-pet-") as temporary:
        frames = (options.frames or Path(temporary)).resolve()
        frames.mkdir(parents=True, exist_ok=True)
        command = [options.blender, "-b", "--factory-startup", "-t", "8", "--python-exit-code", "1", "-P",
                   str(Path(__file__).resolve()), "--", str(frames), options.variant]
        if options.model:
            command.append(str(options.model.resolve()))
        subprocess.run(command, check=True)
        assets = options.out or ASSETS
        pack_assets(frames, assets)
        if options.release:
            from package_pet import pack_release

            pack_release(assets, options.release)


if __name__ == "__main__":
    main()
